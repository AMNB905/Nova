package qs

import "testing"

func TestParseQishuiTranslations(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantTrans string
		wantRoman string
	}{
		{
			name:      "chinese translation",
			raw:       `{"cn":"[00:01.60]如果只是一场梦\n[00:02.88]那该有多好"}`,
			wantTrans: "[00:01.60]如果只是一场梦\n[00:02.88]那该有多好",
		},
		{
			name:      "translation plus romaji",
			raw:       `{"cn":"[00:01.00]你好","roma":"[00:01.00]ni hao"}`,
			wantTrans: "[00:01.00]你好",
			wantRoman: "[00:01.00]ni hao",
		},
		{
			name:      "double encoded",
			raw:       `"{\"zh\":\"[00:01.00]你好\"}"`,
			wantTrans: "[00:01.00]你好",
		},
		{
			name: "empty",
			raw:  "",
		},
	}
	for _, tc := range cases {
		trans, roman := parseQishuiTranslations(tc.raw)
		if trans != tc.wantTrans || roman != tc.wantRoman {
			t.Fatalf("%s: got (%q, %q), want (%q, %q)", tc.name, trans, roman, tc.wantTrans, tc.wantRoman)
		}
	}
}
