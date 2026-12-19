package bd

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"
)

func (s *service) readStoredProfile() *accountProfile {
	if s.profilePath == "" {
		return nil
	}
	raw, err := os.ReadFile(s.profilePath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var p accountProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	return &p
}

func (s *service) writeStoredProfile(p accountProfile) {
	if s.profilePath == "" || strings.TrimSpace(p.UID) == "" {
		return
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return
	}
	if dir := profileDir(s.profilePath); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	_ = os.WriteFile(s.profilePath, raw, 0o600)
}

func profileDir(path string) string {
	idx := strings.LastIndexAny(path, `/\`)
	if idx <= 0 {
		return ""
	}
	return path[:idx]
}

func (s *service) cachedProfile(uid string) *accountProfile {
	s.profileMu.RLock()
	p := s.profile
	s.profileMu.RUnlock()
	if p != nil && p.UID == uid {
		cp := *p
		return &cp
	}
	disk := s.readStoredProfile()
	if disk != nil && disk.UID == uid {
		s.profileMu.Lock()
		if s.profile == nil || s.profile.UID != uid {
			s.profile = disk
		}
		s.profileMu.Unlock()
		return disk
	}
	return nil
}

func (s *service) storeProfile(p accountProfile) {
	if strings.TrimSpace(p.UID) == "" {
		return
	}
	if p.UpdatedAt <= 0 {
		p.UpdatedAt = time.Now().UnixMilli()
	}
	s.profileMu.Lock()
	s.profile = &p
	s.profileMu.Unlock()
	s.writeStoredProfile(p)
}

func parseProfileFromPub(data obj, uid string, cached *accountProfile) accountProfile {
	wire := jObj(data, "userInfo", "userinfo")
	if wire == nil {
		wire = data
	}
	out := accountProfile{UID: uid, UpdatedAt: time.Now().UnixMilli()}
	if cached != nil {
		out.Nickname = cached.Nickname
		out.AvatarURL = cached.AvatarURL
		out.VIPType = cached.VIPType
		out.VIPKnown = cached.VIPKnown
	}
	if nick := jText(wire, "nickname", "name", "userName"); nick != "" {
		out.Nickname = nick
	} else if nick := jText(data, "nickname", "name"); nick != "" {
		out.Nickname = nick
	}
	if avatar := jText(wire, "headImg", "headImgUrl", "headimg", "avatar", "pic"); avatar != "" {
		out.AvatarURL = bdArtworkURL(avatar)
	} else if avatar := jText(data, "headImg", "headImgUrl", "avatar"); avatar != "" {
		out.AvatarURL = bdArtworkURL(avatar)
	}
	var vipVal *int64
	for _, src := range []obj{wire, data, jObj(data, "payInfo", "pay_info")} {
		if src == nil {
			continue
		}
		if v := jInt64(src, "isVip", "is_vip", "vip", "vipType", "vip_type", "svip", "isSvip"); v != nil {
			vipVal = v
			break
		}
		// 有些版本把 isVip 放在嵌套的 vipInfo 中。
		if vi := jObj(src, "vipInfo", "vip_info"); vi != nil {
			if v := jInt64(vi, "isVip", "is_vip", "vip", "vipType"); v != nil {
				vipVal = v
				break
			}
		}
	}
	var vipActive *bool
	if vipVal != nil {
		b := *vipVal > 0
		vipActive = &b
	} else {
		for _, src := range []obj{wire, data} {
			if src == nil {
				continue
			}
			if exp := jInt64(src, "vipEndTime", "vip_end_time", "vipExpireTime", "vip_expire_time", "vipEnd"); exp != nil && *exp > 0 {
				sec := *exp
				if sec > 9_999_999_999 {
					sec /= 1000
				}
				b := sec > time.Now().Unix()
				vipActive = &b
				break
			}
		}
	}
	if vipActive != nil {
		out.VIPKnown = true
		if *vipActive {
			out.VIPType = 1
		} else {
			out.VIPType = 0
		}
	}
	return out
}

func (s *service) refreshProfile(ctx context.Context, c *Credentials) accountProfile {
	cached := s.cachedProfile(c.UID)
	data, err := s.winAPI(ctx, http.MethodGet, "ucenter/users/pub/"+c.UID, [][2]string{
		{"fromUid", c.UID}, {"platform", "ios"},
	}, nil, c, "", nil)
	if err != nil {
		if cached != nil {
			return *cached
		}
		return accountProfile{UID: c.UID, UpdatedAt: time.Now().UnixMilli()}
	}
	p := parseProfileFromPub(data, c.UID, cached)
	s.storeProfile(p)
	return p
}

func sessionFromProfile(c *Credentials, p *accountProfile) Session {
	if c == nil || !positiveDigits(c.UID) || strings.TrimSpace(c.Token) == "" {
		return Session{LoggedIn: false, Message: "未登录波点音乐"}
	}
	sess := Session{LoggedIn: true, UserID: c.UID}
	if p != nil {
		sess.Nickname = p.Nickname
		sess.AvatarURL = p.AvatarURL
		sess.VIPType = p.VIPType
		sess.VIPKnown = p.VIPKnown
		sess.UpdatedAt = profileUpdatedAt(p.UpdatedAt)
	}
	return sess
}

// sessionFor 返回账号状态；refresh 为 true 时向上游刷新昵称/头像/VIP，
// 失败则回退本地缓存，保证 App 仍能展示已登录状态。
func (s *service) sessionFor(ctx context.Context, c *Credentials, refresh bool) Session {
	if c == nil || !positiveDigits(c.UID) || strings.TrimSpace(c.Token) == "" {
		return Session{LoggedIn: false, Message: "未登录波点音乐"}
	}
	if !refresh {
		return sessionFromProfile(c, s.cachedProfile(c.UID))
	}
	cached := s.cachedProfile(c.UID)
	data, err := s.winAPI(ctx, http.MethodGet, "ucenter/users/pub/"+c.UID, [][2]string{
		{"fromUid", c.UID}, {"platform", "ios"},
	}, nil, c, "", nil)
	if err != nil {
		if cached != nil {
			return sessionFromProfile(c, cached)
		}
		sess := Session{LoggedIn: true, UserID: c.UID, Message: "账号资料刷新失败"}
		return sess
	}
	p := parseProfileFromPub(data, c.UID, cached)
	s.storeProfile(p)
	return sessionFromProfile(c, &p)
}
