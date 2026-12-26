package message

import (
	"encoding/base64"
	"strings"
	"testing"
)

const digestTestHeader = "From: Juno Vale <juno@example.test>\r\nTo: Robin <robin@example.test>\r\nSubject: Garden plans\r\nDate: Mon, 03 Mar 2025 10:00:00 +0000\r\nMessage-ID: <garden@example.test>\r\n"

func digestTestPlain(body string) string {
	return digestTestHeader + "Content-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
}

func digestTestMultipart(text, html, file string) string {
	return digestTestHeader + "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=outer\r\n\r\n" +
		"--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n" +
		"--inner\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html + "\r\n--inner--\r\n" +
		"--outer\r\nContent-Type: application/pdf; name=plan.pdf\r\nContent-Disposition: attachment; filename=plan.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte(file)) + "\r\n--outer--\r\n"
}

// The same message has the same digest however a server encoded it and
// whatever it added on the way.
func TestContentDigestKnowsTheSameMessage(t *testing.T) {
	plain := digestTestPlain("The tomatoes go by the fence. Café at nine?")
	rich := digestTestMultipart("See the plan.", `<p>See the <a href="https://garden.example/plan">plan</a>.</p>`, "beds and paths")
	for name, pair := range map[string][2]string{
		"other line endings": {plain, strings.ReplaceAll(plain, "\r\n", "\n")},
		"headers added by a server": {plain, "Received: from mx.example.test by mail.example.test; Mon, 03 Mar 2025 10:00:02 +0000\r\n" +
			"DKIM-Signature: v=1; a=rsa-sha256; d=example.test\r\n" + plain},
		"another transfer encoding": {plain, digestTestHeader + "Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nThe tomatoes go by the =\r\nfence. Caf=C3=A9 at nine?\r\n"},
		"another charset":           {plain, digestTestHeader + "Content-Type: text/plain; charset=iso-8859-1\r\n\r\nThe tomatoes go by the fence. Caf\xe9 at nine?\r\n"},
		"other lines":               {plain, digestTestPlain("The tomatoes go\r\nby the fence.\r\nCafé at nine?\r\n")},
		"an encoded subject":        {plain, strings.Replace(plain, "Subject: Garden plans", "Subject: =?utf-8?Q?Garden_plans?=", 1)},
		"another time zone":         {plain, strings.Replace(plain, "10:00:00 +0000", "12:00:00 +0200", 1)},
		"names left out":            {plain, strings.Replace(plain, "Juno Vale <juno@example.test>", "JUNO@example.test", 1)},
		// Outlook writes the plain text itself, wraps the HTML in its own
		// page and styles, and uses other boundaries.
		"rebuilt by Outlook": {rich, strings.NewReplacer("outer", "_000_", "inner", "_001_").Replace(digestTestMultipart("See the plan<https://garden.example/plan>.",
			"<html><head>\r\n<meta http-equiv=\"Content-Type\" content=\"text/html; charset=utf-8\"><style>p { margin: 0 }</style></head><body>\r\n<p>See the <a href=\"https://garden.example/plan\">\r\nplan</a>.</p>\r\n</body></html>", "beds and paths"))},
	} {
		if ContentDigest([]byte(pair[0])) != ContentDigest([]byte(pair[1])) {
			t.Errorf("%s: taken for a different message", name)
		}
	}
}

// Messages that share a Message-ID and say different things have different
// digests, down to one link or one attachment.
func TestContentDigestTellsMessagesApart(t *testing.T) {
	html := `<p>See the <a href="https://garden.example/plan">plan</a>.</p>`
	plain := digestTestPlain("The tomatoes go by the fence.")
	rich := digestTestMultipart("See the plan.", html, "beds and paths")
	cut := rich[:strings.Index(rich, "--outer--")]
	for name, pair := range map[string][2]string{
		"text":              {plain, digestTestPlain("The tomatoes go by the shed.")},
		"a line at the end": {plain, digestTestPlain("The tomatoes go by the fence.\r\n-- \r\nGarden list, leave at any time")},
		"date":              {plain, strings.Replace(plain, "10:00:00", "10:00:01", 1)},
		"unreadable date":   {strings.Replace(plain, "Mon, 03 Mar 2025 10:00:00 +0000", "Monday", 1), strings.Replace(plain, "Mon, 03 Mar 2025 10:00:00 +0000", "Tuesday", 1)},
		"subject":           {plain, strings.Replace(plain, "Garden plans", "Garden plan", 1)},
		"sender":            {plain, strings.Replace(plain, "juno@example.test", "june@example.test", 1)},
		"recipient":         {plain, strings.Replace(plain, "robin@example.test", "sky@example.test", 1)},
		"link":              {rich, digestTestMultipart("See the plan.", strings.Replace(html, "/plan\"", "/other\"", 1), "beds and paths")},
		"HTML text":         {rich, digestTestMultipart("See the plan.", strings.Replace(html, "See", "Read", 1), "beds and paths")},
		"attachment":        {rich, digestTestMultipart("See the plan.", html, "beds and a pond")},
		"missing part":      {rich, plain},
		"cut short":         {cut, rich},
		"cut elsewhere":     {cut, cut[:len(cut)-8]},
		"no headers at all": {"just text", "other text"},
	} {
		if ContentDigest([]byte(pair[0])) == ContentDigest([]byte(pair[1])) {
			t.Errorf("%s: taken for the same message", name)
		}
	}
}

// A text part beside an HTML one that isn't another version of it, as the
// footer a mailing list adds, counts.
func TestContentDigestCountsTextBesideHTML(t *testing.T) {
	message := func(footer string) []byte {
		return []byte(digestTestHeader + "Content-Type: multipart/mixed; boundary=outer\r\n\r\n--outer\r\nContent-Type: text/html\r\n\r\n<p>Hello</p>\r\n" +
			"--outer\r\nContent-Type: text/plain\r\n\r\n" + footer + "\r\n--outer--\r\n")
	}
	if ContentDigest(message("Garden list")) == ContentDigest(message("Kitchen list")) {
		t.Fatal("messages with different footers are taken for the same")
	}
}
