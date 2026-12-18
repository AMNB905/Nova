package system

import (
	"errors"
	"net/http"
	"strings"

	"ammusic/internal/source/kg"
)

// actionKGQRCreate starts a Kugou QR login and returns the QR image as a data URL.
func (s *srv) actionKGQRCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET 或 POST")
		return
	}
	edition := strings.TrimSpace(r.URL.Query().Get("edition"))
	if edition == "" && r.Method == http.MethodPost {
		body := jsonBody(r)
		if v, ok := body["edition"].(string); ok {
			edition = strings.TrimSpace(v)
		}
	}
	ticket, image, err := kg.QRCreate(r.Context(), edition)
	if err != nil {
		if strings.Contains(err.Error(), "edition") {
			writeCode(w, http.StatusBadRequest, 400, err.Error())
			return
		}
		writeCode(w, http.StatusBadGateway, 502, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "ticket": ticket.Ticket, "content": ticket.Content,
		"edition": ticket.Edition, "expiresAt": ticket.ExpiresAt, "image": image,
	})
}

// actionKGQRCheck polls a Kugou QR login ticket.
func (s *srv) actionKGQRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeCode(w, http.StatusMethodNotAllowed, 405, "仅支持 GET")
		return
	}
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket == "" {
		writeCode(w, http.StatusBadRequest, 400, "缺少 ticket 参数")
		return
	}
	edition := strings.TrimSpace(r.URL.Query().Get("edition"))
	res, err := kg.QRCheck(r.Context(), edition, ticket)
	if err != nil {
		if errors.Is(err, kg.ErrQRNotFound) {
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
