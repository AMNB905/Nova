package cookie

import (
	"strings"
	"testing"
)

func TestQQValidationRequiresRealMusicTicketAndCanonicalFields(t *testing.T) {
	valid := Validate(QQ, "uin=123; musicid=123; qqmusic_uin=123; qm_keyst=real; qqmusic_key=real; musickey=real; nickname=测试")
	if !valid.FormatValid || len(valid.MissingFields) != 0 {
		t.Fatalf("valid Songguo-style QQ cookie rejected: %+v", valid)
	}
	webOnly := Validate(QQ, "uin=123; p_skey=web-only; skey=web-only")
	if webOnly.FormatValid || !strings.Contains(strings.Join(webOnly.MissingFields, ","), "qm_keyst") {
		t.Fatalf("QQ web cookies must not satisfy playback ticket validation: %+v", webOnly)
	}
	missingUIN := Validate(QQ, "qqmusic_key=real")
	if missingUIN.FormatValid || !strings.Contains(strings.Join(missingUIN.MissingFields, ","), "uin") {
		t.Fatalf("missing QQ uin not reported: %+v", missingUIN)
	}
	if _, err := NormalizeFor(QQ, "uin=123; p_skey=web-only"); err == nil {
		t.Fatal("QQ cookie without real playback ticket normalized")
	}
}
