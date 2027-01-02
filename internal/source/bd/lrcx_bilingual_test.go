package bd

import (
	"strings"
	"testing"
)

func TestSplitLrcxBilingualPairsTranslationWithOriginal(t *testing.T) {
	lrcx := strings.Join([]string{
		"[kuwo:13310]",
		"[ti:Lemon]",
		"[offset:0]",
		"[00:01.547]<1131,-1131>夢<1423,85>な<1695,705>ら<2691,369>ば",
		"[00:02.880]<0,0>如<0,0>果<0,0>只<0,0>是<0,0>一<0,0>场<0,0>梦",
		"[00:02.880]<912,-912>ど<1664,-448>れ<1816,808>ほ<2992,304>ど",
		"[00:06.882]<0,0>那<0,0>该<0,0>有<0,0>多<0,0>好",
		"[00:06.882]<1128,-1128>未<2480,-976>だ<3176,632>に",
	}, "\n")
	original, translation := splitLrcxBilingual(lrcx)
	if strings.Contains(original, "如果") || strings.Contains(original, "那该") {
		t.Fatalf("original lrc mixed translation: %q", original)
	}
	for _, want := range []string{"[00:01.547]夢ならば", "[00:02.880]どれほど", "[00:06.882]未だに"} {
		if !strings.Contains(original, want) {
			t.Fatalf("original lrc missing %q: %q", want, original)
		}
	}
	// 译文行时间取它翻译的原词行时间，而不是上游放在下一行的时间。
	wantTrans := "[00:01.547]如果只是一场梦\n[00:02.880]那该有多好"
	if translation != wantTrans {
		t.Fatalf("translation lrc = %q, want %q", translation, wantTrans)
	}
	if !strings.Contains(original, "[ti:Lemon]") {
		t.Fatalf("metadata lost: %q", original)
	}
}

func TestConvertLrcxToKrcSkipsTranslationLines(t *testing.T) {
	lrcx := "[kuwo:13310]\n[00:01.547]<1131,-1131>夢<1423,85>な\n[00:02.880]<0,0>如<0,0>果\n[00:02.880]<912,-912>ど<1664,-448>れ\n"
	krc := convertLrcxToKrc(lrcx)
	if strings.Contains(krc, "如") || strings.Contains(krc, "果") {
		t.Fatalf("krc mixed translation: %q", krc)
	}
	if !strings.Contains(krc, "夢") || !strings.Contains(krc, "ど") {
		t.Fatalf("krc missing original lines: %q", krc)
	}
}
