package kg

import (
	"encoding/base64"
	"errors"
	qrcode "github.com/skip2/go-qrcode"
)

// ErrQRNotFound is returned when a QR ticket is unknown or expired.
var ErrQRNotFound = errors.New("二维码票据不存在或已过期，请重新获取")

// QRPNG renders the login content of a pending ticket as a PNG image.
func (s *service) QRPNG(ticketID string) ([]byte, error) {
	state, ok := s.qr.get(ticketID)
	if !ok || state.Content == "" {
		return nil, ErrQRNotFound
	}
	return qrcode.Encode(state.Content, qrcode.Medium, 360)
}

// QRDataURL renders the ticket QR code as a data URL for admin panels.
func (s *service) QRDataURL(ticketID string) (string, error) {
	raw, err := s.QRPNG(ticketID)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw), nil
}
