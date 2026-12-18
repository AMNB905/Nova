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

func adminEdition(editionRaw string) (Edition, error) {
	switch strings.ToLower(strings.TrimSpace(editionRaw)) {
	case "", "concept":
		return Concept, nil
	case "standard":
		return Standard, nil
	default:
		return Edition{}, errors.New("edition 仅支持 concept 或 standard")
	}
}

func adminServiceFor(editionRaw string) (*service, Edition, error) {
	edition, err := adminEdition(editionRaw)
	if err != nil {
		return nil, Edition{}, err
	}
	s := serviceFor(edition)
	if s == nil || s.creds == nil {
		return nil, Edition{}, errors.New("酷狗模块尚未初始化")
	}
	return s, edition, nil
}

// AdminCredentialSnapshot returns the current cookie and file metadata for the
// requested edition ("concept" by default, or "standard").
func AdminCredentialSnapshot(editionRaw string) AdminSnapshot {
	s, _, err := adminServiceFor(editionRaw)
	if err != nil {
		return AdminSnapshot{}
	}
	snap := AdminSnapshot{Cookie: s.creds.Cookie()}
	snap.Exists, snap.Bytes, snap.UpdatedAt = s.creds.FileInfo()
	return snap
}

// AdminCredentialPath returns the active cookie file path for the edition.
func AdminCredentialPath(editionRaw string) string {
	s, _, err := adminServiceFor(editionRaw)
	if err != nil {
		if edition, e := adminEdition(editionRaw); e == nil && edition.StoredValue == Standard.StoredValue {
			return defaultStandardCookieFile
		}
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

// AdminSave stores a cookie for the given edition (concept by default).
func AdminSave(raw, editionRaw string) (Session, string, error) {
	s, edition, err := adminServiceFor(editionRaw)
	if err != nil {
		return Session{}, "", err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Session{}, "", errors.New("cookie 不能为空")
	}
	candidate := setEditionCookie(raw, edition)
	if _, err := kugouAuth(candidate); err != nil {
		return Session{}, "", errors.New("酷狗登录 cookie 缺少 userid/token")
	}
	if err := s.creds.Save(candidate); err != nil {
		return Session{}, "", err
	}
	s.resetCheckInState()
	s.notifyCheckIn()
	return s.inspectSession(candidate), edition.StoredValue, nil
}

// AdminClear removes the stored cookie for the given edition.
func AdminClear(editionRaw string) error {
	s, _, err := adminServiceFor(editionRaw)
	if err != nil {
		return err
	}
	return s.creds.Clear()
}

// QRCreate starts a Kugou QR login for the admin panel.
func QRCreate(ctx context.Context, editionRaw string) (*QRLoginTicket, string, error) {
	s, edition, err := adminServiceFor(editionRaw)
	if err != nil {
		return nil, "", err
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
func QRCheck(ctx context.Context, editionRaw, ticketID string) (*QRLoginStatus, error) {
	s, _, err := adminServiceFor(editionRaw)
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
		s.notifyCheckIn()
	}
	return res, nil
}
