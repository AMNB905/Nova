package kg

import (
	"context"
	"errors"
	"strings"
	"time"
)

// AdminSnapshot describes the stored Kugou credential without exposing it in
// list responses. Cookie is only read by the explicit cookie_get action.
type AdminSnapshot struct {
	Cookie    string
	Exists    bool
	Bytes     int64
	UpdatedAt time.Time
}

func adminService() (*service, error) {
	s := defaultService
	if s == nil || s.creds == nil {
		return nil, errors.New("酷狗模块尚未初始化")
	}
	return s, nil
}

// AdminCredentialSnapshot returns the current cookie and file metadata.
func AdminCredentialSnapshot() AdminSnapshot {
	s, err := adminService()
	if err != nil {
		return AdminSnapshot{}
	}
	snap := AdminSnapshot{Cookie: s.creds.Cookie()}
	snap.Exists, snap.Bytes, snap.UpdatedAt = s.creds.FileInfo()
	return snap
}

// AdminCredentialPath returns the active cookie file path.
func AdminCredentialPath() string {
	s, err := adminService()
	if err != nil {
		return defaultCookieFile
	}
	return s.creds.path
}

func (s *service) resetCheckInState() {
	if s.checkInMu == nil {
		return
	}
	s.checkInMu <- struct{}{}
	s.checkInDone = map[string]bool{}
	s.checkInRetry = map[string]time.Time{}
	<-s.checkInMu
}

// AdminSave stores a cookie for the given edition (concept by default; an
// empty edition keeps the edition already recorded in the cookie/proxy value).
func AdminSave(raw, editionRaw string) (Session, string, error) {
	s, err := adminService()
	if err != nil {
		return Session{}, "", err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Session{}, "", errors.New("cookie 不能为空")
	}
	edition := editionFromCookie(raw)
	if strings.TrimSpace(editionRaw) != "" {
		switch strings.ToLower(strings.TrimSpace(editionRaw)) {
		case "concept":
			edition = Concept
		case "standard":
			edition = Standard
		default:
			return Session{}, "", errors.New("edition 仅支持 concept 或 standard")
		}
	} else if strings.TrimSpace(raw) == "" || editionFromCookie(raw).StoredValue == "" {
		edition = Concept
	}
	candidate := setEditionCookie(raw, edition)
	if _, err := kugouAuth(candidate); err != nil {
		return Session{}, "", errors.New("酷狗登录 cookie 缺少 userid/token")
	}
	if err := s.creds.Save(candidate); err != nil {
		return Session{}, "", err
	}
	s.resetCheckInState()
	return s.inspectSession(candidate), edition.StoredValue, nil
}

// AdminClear removes the stored cookie.
func AdminClear() error {
	s, err := adminService()
	if err != nil {
		return err
	}
	return s.creds.Clear()
}

// QRCreate starts a Kugou QR login for the admin panel.
func QRCreate(ctx context.Context, editionRaw string) (*QRLoginTicket, string, error) {
	s, err := adminService()
	if err != nil {
		return nil, "", err
	}
	edition := Concept
	switch strings.ToLower(strings.TrimSpace(editionRaw)) {
	case "", "concept":
		edition = Concept
	case "standard":
		edition = Standard
	default:
		return nil, "", errors.New("edition 仅支持 concept 或 standard")
	}
	ticket, err := s.createKugouQR(ctx, edition)
	if err != nil {
		return nil, "", err
	}
	image, err := s.QRDataURL(ticket.Ticket)
	if err != nil {
		return nil, "", err
	}
	return ticket, image, nil
}

// QRCheck polls a pending Kugou QR login and persists the credential on success.
func QRCheck(ctx context.Context, ticketID string) (*QRLoginStatus, error) {
	s, err := adminService()
	if err != nil {
		return nil, err
	}
	ticketID = strings.TrimSpace(ticketID)
	if ticketID == "" {
		return nil, errors.New("缺少 ticket 参数")
	}
	res, err := s.checkKugouQR(ctx, ticketID)
	if err != nil {
		return nil, err
	}
	if res.Status == "success" {
		s.resetCheckInState()
	}
	return res, nil
}
