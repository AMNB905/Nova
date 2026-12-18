package kg

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// checkInState is the persisted result of the daily concept benefit claim.
// It lets the server skip already-confirmed days across restarts and keeps a
// bounded retry schedule when the upstream temporarily fails.
type checkInState struct {
	Day         string `json:"day,omitempty"`
	UserHash    string `json:"userHash,omitempty"`
	Confirmed   bool   `json:"confirmed,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	NextRetryAt int64  `json:"nextRetryAt,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	UpdatedAt   int64  `json:"updatedAt,omitempty"`
}

// CheckInStatus is returned by GET <prefix>/api/checkin/status.
type CheckInStatus struct {
	Edition     string `json:"edition"`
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

func shanghaiDay() string {
	return time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

func (s *service) loadCheckInState() checkInState {
	if s == nil || strings.TrimSpace(s.checkInStatePath) == "" {
		return checkInState{}
	}
	s.checkInStateMu.Lock()
	defer s.checkInStateMu.Unlock()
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

// autoCheckOnce claims today's concept benefit when due. It never reports
// errors to the caller; failures are recorded in checkin_state.json.
func (s *service) autoCheckOnce(ctx context.Context) {
	if s == nil || s.edition.StoredValue != Concept.StoredValue {
		return
	}
	cookie := s.creds.Cookie()
	auth, err := kugouAuth(cookie)
	if err != nil {
		return
	}
	day := shanghaiDay()
	userHash := md5HexText(auth.UserID)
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
	res, claimErr := s.claimConceptBenefit(ctx)
	if claimErr == nil && res.Confirmed {
		// claimConceptBenefit already persisted the confirmed marker.
		cur := s.loadCheckInState()
		if cur.Confirmed && cur.Day == day && cur.UserHash == userHash {
			return
		}
		s.saveCheckInState(checkInState{Day: day, UserHash: userHash, Confirmed: true, UpdatedAt: time.Now().UnixMilli()})
		return
	}
	cur := s.loadCheckInState()
	if cur.Confirmed && cur.Day == day && cur.UserHash == userHash {
		return
	}
	if st.Day != day || st.UserHash != userHash {
		st = checkInState{Day: day, UserHash: userHash}
	}
	st.Confirmed = false
	st.Attempts++
	st.NextRetryAt = now + autoCheckInBackoff(st.Attempts).Milliseconds()
	if claimErr != nil {
		st.LastError = claimErr.Error()
	} else {
		st.LastError = res.Message
	}
	st.UpdatedAt = now
	s.saveCheckInState(st)
}

func (s *service) notifyCheckIn() {
	if s == nil || s.edition.StoredValue != Concept.StoredValue || s.checkInWake == nil {
		return
	}
	select {
	case s.checkInWake <- struct{}{}:
	default:
	}
}

// StartAutoCheckIn starts the process-wide daily concept check-in worker. It
// runs once at startup (catching up if the server was offline across midnight)
// and then every minute, waking immediately after a credential update.
func StartAutoCheckIn(ctx context.Context) {
	s := serviceFor(Concept)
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

// CheckInStatusSnapshot builds the current auto check-in view for an endpoint.
func (s *service) checkInStatusSnapshot() CheckInStatus {
	day := shanghaiDay()
	out := CheckInStatus{Edition: s.edition.StoredValue, Auto: s.edition.StoredValue == Concept.StoredValue, Day: day}
	cookie := s.creds.Cookie()
	auth, err := kugouAuth(cookie)
	if err != nil {
		out.Message = "未登录"
		return out
	}
	out.LoggedIn = true
	out.UserID = auth.UserID
	userHash := md5HexText(auth.UserID)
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
		out.Message = "今日酷狗概念版听歌福利已领取"
	} else if out.Auto {
		out.Message = "今日酷狗概念版听歌福利待领取"
	} else {
		out.Message = "酷狗每日听歌福利仅支持概念版账号领取"
	}
	return out
}
