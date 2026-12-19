package system

import (
	"errors"
	"net/http"
	"strings"

	"ammusic/internal/source/bd"
)

// actionBDQRCreate starts a Bodian QR login and returns the QR image as a data URL.
func (s *srv) actionBDQRCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET 或 POST")
		return
	}
	ticket, image, err := bd.QRCreate(r.Context())
	if err != nil {
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "ticket": ticket.TicketID, "content": ticket.Content,
		"expiresAt": ticket.ExpiresAt, "image": image,
	})
}

// actionBDQRCheck polls a Bodian QR login ticket.
func (s *srv) actionBDQRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
		return
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		writeCode(w, http.StatusBadRequest, 400, "缺少 ticket 参数")
		return
	}
	res, err := bd.QRCheck(r.Context(), ticket)
	if err != nil {
		if errors.Is(err, bd.ErrQRNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"code": 0, "status": "expired", "message": err.Error()})
			return
		}
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "status": res.Status, "message": res.Message, "session": res.Session,
	})
}
