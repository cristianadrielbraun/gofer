package message

import "testing"

func TestBaseSubjectDropsReplyAndForwardPrefixes(t *testing.T) {
	for _, subject := range []string{"Re: Plans", "RE: Fwd: Plans", "RV: Plans", "Fw: RV: Plans", "[Fwd: Plans]", "Plans (fwd)", "答复: Plans", "回复：Plans", "转发: 答复: Plans", "Re: 转发：Plans", "AW: Plans", "WG: AW: Plans", "SV: Plans", "VS: Plans", "Antw: Plans", "Doorst: Plans", "RES: Plans", "ENC: Re: Plans", "TR: Plans", "Odp: Plans", "Rif: Plans"} {
		if got := BaseSubject(subject); got != "plans" {
			t.Errorf("BaseSubject(%q) = %q, want %q", subject, got, "plans")
		}
		if !IsReplyOrForwardSubject(subject) {
			t.Errorf("IsReplyOrForwardSubject(%q) = false", subject)
		}
	}
	for _, subject := range []string{"Awards: Plans", "Resume: Plans", "Travel: Plans", "SVG: Plans"} {
		if IsReplyOrForwardSubject(subject) || BaseSubject(subject) == "plans" {
			t.Errorf("%q has a word that starts like a prefix, not a prefix", subject)
		}
	}
	if IsReplyOrForwardSubject("Plans for RV: trips") {
		t.Error("a subject with RV: inside it is not a forward")
	}
	if got := BaseSubject("回复率：本周"); got != "回复率：本周" || IsReplyOrForwardSubject("回复率：本周") {
		t.Errorf("a subject starting with a word that begins with 回复 is not a reply: BaseSubject = %q", got)
	}
}

// Some letters take more bytes in lower case, such as Ⱥ, and a byte that
// isn't UTF-8 becomes a longer one, so a place found in the lowercase subject
// can be past the end of the subject itself.
func TestBaseSubjectWithLettersThatGrowInLowerCase(t *testing.T) {
	for subject, want := range map[string]string{
		"Re[\u023a\u023a:":         "",
		"fw[\u023a\u023a:":         "",
		"Re[\u023a\u023a]: Plans":  "plans",
		"Re[\xff\xff:":             "",
		"Re[\xff\xff]: Plans":      "plans",
		"\u023a\u023a\u023a (fwd)": "\u2c65\u2c65\u2c65",
	} {
		if got := BaseSubject(subject); got != want {
			t.Errorf("BaseSubject(%q) = %q, want %q", subject, got, want)
		}
	}
}
