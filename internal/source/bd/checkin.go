package bd

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type checkInState struct {
	Day         string `json:"day,omitempty"`
	UserHash    string `json:"userHash,omitempty"`
	Confirmed   bool   `json:"confirmed,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	NextRetryAt int64  `json:"nextRetryAt,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	UpdatedAt   int64  `json:"updatedAt,omitempty"`
}

// CheckInResult 为手动/自动签到返回结果。
type CheckInResult struct {
	Confirmed bool   `json:"confirmed"`
	Already   bool   `json:"already"`
	Day       string `json:"day"`
	Message   string `json:"message"`
}

// CheckInStatus 为自动签到状态。
type CheckInStatus struct {
	Auto        bool   `json:"auto"`
	LoggedIn    bool   `json:"loggedIn"`
	UserID      string `json:"userId,omitempty"`
	Day         string `json:"day"`
	Confirmed   bool   `json:"confirmed"`
	Already     bool   `json:"already,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	NextRetryAt int64  `json:"nextRetryAt,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	Message     string `json:"message,omitempty"`
	UpdatedAt   int64  `json:"updatedAt,omitempty"`
}

func bdShanghaiDay() string {
	return time.Now().In(bdCSTZone).Format("2006-01-02")
}

func md5HexText(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (s *service) loadCheckInState() checkInState {
	if s == nil || strings.TrimSpace(s.checkInStatePath) == "" {
		return checkInState{}
	}
	raw, err := os.ReadFile(s.checkInStatePath)
	if err != nil || len(raw) > 64<<10 {
		return checkInState{}
	}
	var st checkInState
	if json.Unmarshal(raw, &st) != nil {
		return checkInState{}
	}
	return st
}

func (s *service) saveCheckInState(st checkInState) {
	if s == nil || strings.TrimSpace(s.checkInStatePath) == "" {
		return
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	s.checkInStateMu.Lock()
	defer s.checkInStateMu.Unlock()
	dir := filepath.Dir(s.checkInStatePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp := s.checkInStatePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, s.checkInStatePath)
}

func (s *service) checkInConfirmedOnDisk(day, userHash string) bool {
	st := s.loadCheckInState()
	return st.Confirmed && st.Day == day && st.UserHash == userHash
}

func (s *service) markCheckInConfirmed(day, userHash string) {
	s.saveCheckInState(checkInState{
		Day: day, UserHash: userHash, Confirmed: true,
		UpdatedAt: time.Now().UnixMilli(),
	})
}

func autoCheckInBackoff(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return 5 * time.Minute
	case attempts == 2:
		return 15 * time.Minute
	case attempts == 3:
		return 30 * time.Minute
	default:
		return 60 * time.Minute
	}
}

// classifyBodianDailyCheckInResponse 仅当 HTTP 200 且业务 code==200 时判成功。
func classifyBodianDailyCheckInResponse(httpOK bool, root obj) bool {
	return httpOK && root != nil && jIntVal(root, "code") == 200
}

// claimBodianBenefit 领取当日波点音乐听歌福利（每日签到）。
func (s *service) claimBodianBenefit(ctx context.Context) (CheckInResult, error) {
	c := s.creds.Creds()
	day := bdShanghaiDay()
	result := CheckInResult{Day: day}
	if c == nil || !bdAuthValid(c) {
		result.Message = "请先登录波点音乐"
		return result, errors.New(result.Message)
	}
	userHash := md5HexText(c.UID)
	marker := userHash + ":" + day

	s.checkInMu.Lock()
	defer s.checkInMu.Unlock()
	if s.checkInConfirmedOnDisk(day, userHash) {
		result.Confirmed = true
		result.Already = true
		result.Message = "今日波点音乐每日签到已完成"
		return result, nil
	}

	status, root, reqErr := s.winRawRequest(ctx, "GET", "ucenter/vip/give/popup", [][2]string{
		{"action", "play"},
	}, nil, c, "", nil)
	debugMarker := marker
	_ = debugMarker
	confirmed := false
	reason := ""
	if reqErr != nil {
		reason = "网络请求失败"
	} else if status != 200 {
		reason = fmt.Sprintf("HTTP %d", status)
	} else if !classifyBodianDailyCheckInResponse(true, root) {
		if msg := jText(root, "msg", "message"); msg != "" {
			reason = msg
		} else if code := jIntVal(root, "code"); code != 0 {
			reason = fmt.Sprintf("code %d", code)
		} else {
			reason = "接口未返回成功"
		}
	} else {
		confirmed = true
	}
	if confirmed {
		s.markCheckInConfirmed(day, userHash)
		result.Confirmed = true
		result.Message = "今日波点音乐每日签到成功"
		return result, nil
	}

	now := time.Now().UnixMilli()
	st := s.loadCheckInState()
	if st.Day != day || st.UserHash != userHash {
		st = checkInState{Day: day, UserHash: userHash}
	}
	st.Confirmed = false
	st.Attempts++
	st.NextRetryAt = now + autoCheckInBackoff(st.Attempts).Milliseconds()
	st.LastError = reason
	st.UpdatedAt = now
	s.saveCheckInState(st)
	result.Message = "波点音乐签到失败：" + reason
	return result, errors.New(result.Message)
}

func (s *service) autoCheckOnce(ctx context.Context) {
	if s == nil {
		return
	}
	c := s.creds.Creds()
	if c == nil || !bdAuthValid(c) {
		return
	}
	day := bdShanghaiDay()
	userHash := md5HexText(c.UID)
	now := time.Now().UnixMilli()
	st := s.loadCheckInState()
	if st.Day == day && st.UserHash == userHash {
		if st.Confirmed {
			return
		}
		if st.NextRetryAt > now {
			return
		}
	}
	_, _ = s.claimBodianBenefit(ctx)
}

func (s *service) notifyCheckIn() {
	if s == nil || s.checkInWake == nil {
		return
	}
	select {
	case s.checkInWake <- struct{}{}:
	default:
	}
}

// StartAutoCheckIn 启动波点每日自动签到后台任务：启动时立即补签一次，
// 之后每分钟检查一次，并在凭据更新后立即唤醒。
func StartAutoCheckIn(ctx context.Context) {
	s := defaultService()
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		s.autoCheckOnce(ctx)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.autoCheckOnce(ctx)
			case <-s.checkInWake:
				s.autoCheckOnce(ctx)
			}
		}
	}()
}

// checkInStatusSnapshot 返回当前签到状态。
func (s *service) checkInStatusSnapshot() CheckInStatus {
	day := bdShanghaiDay()
	out := CheckInStatus{Auto: true, Day: day}
	c := s.creds.Creds()
	if c == nil || !bdAuthValid(c) {
		out.Message = "未登录"
		return out
	}
	out.LoggedIn = true
	out.UserID = c.UID
	userHash := md5HexText(c.UID)
	st := s.loadCheckInState()
	if st.Day == day && st.UserHash == userHash {
		out.Confirmed = st.Confirmed
		out.Already = st.Confirmed
		out.Attempts = st.Attempts
		out.NextRetryAt = st.NextRetryAt
		out.LastError = st.LastError
		out.UpdatedAt = st.UpdatedAt
	}
	if out.Confirmed {
		out.Message = "今日波点音乐每日签到已完成"
	} else {
		out.Message = "今日波点音乐每日签到待领取"
	}
	return out
}
