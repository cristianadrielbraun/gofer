package message

import "testing"

const testPGPArmor = "-----BEGIN PGP MESSAGE-----\n\nhQEMA0xhbHVuY2hvbmZyaWRheQ==\n=AbCd\n-----END PGP MESSAGE-----"

func TestPGPMessage(t *testing.T) {
	header := "From: alex@example.com\r\nTo: sam@example.com\r\nSubject: Lunch on Friday?\r\nMIME-Version: 1.0\r\n"
	crlfArmor := "-----BEGIN PGP MESSAGE-----\r\n\r\nhQEMA0xhbHVuY2hvbmZyaWRheQ==\r\n=AbCd\r\n-----END PGP MESSAGE-----"
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "inline in a plain text body",
			raw:  header + "Content-Type: text/plain; charset=utf-8\r\n\r\nSee below.\r\n\r\n" + crlfArmor + "\r\n\r\nAlex\r\n",
			want: testPGPArmor,
		},
		{
			name: "inline in the text alternative",
			raw: header + "Content-Type: multipart/alternative; boundary=alt\r\n\r\n" +
				"--alt\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + crlfArmor + "\r\n" +
				"--alt\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<pre>encrypted</pre>\r\n--alt--\r\n",
			want: testPGPArmor,
		},
		{
			name: "PGP/MIME",
			raw: header + "Content-Type: multipart/encrypted; protocol=\"application/pgp-encrypted\"; boundary=enc\r\n\r\n" +
				"--enc\r\nContent-Type: application/pgp-encrypted\r\n\r\nVersion: 1\r\n" +
				"--enc\r\nContent-Type: application/octet-stream; name=encrypted.asc\r\nContent-Disposition: inline; filename=encrypted.asc\r\n\r\n" + crlfArmor + "\r\n--enc--\r\n",
			want: testPGPArmor,
		},
		{
			name: "quoted block is skipped for a later one",
			raw:  header + "Content-Type: text/plain\r\n\r\n> " + crlfArmor + "\r\n\r\n" + crlfArmor + "\r\n",
			want: testPGPArmor,
		},
		{
			name: "only quoted",
			raw:  header + "Content-Type: text/plain\r\n\r\n> " + crlfArmor + "\r\n",
		},
		{
			name: "unfinished block",
			raw:  header + "Content-Type: text/plain\r\n\r\n-----BEGIN PGP MESSAGE-----\r\n\r\nhQEMA0xh\r\n",
		},
		{
			name: "encrypted file attached",
			raw: header + "Content-Type: multipart/mixed; boundary=mix\r\n\r\n" +
				"--mix\r\nContent-Type: text/plain\r\n\r\nThe menu is attached.\r\n" +
				"--mix\r\nContent-Type: text/plain; name=menu.txt.asc\r\nContent-Disposition: attachment; filename=menu.txt.asc\r\n\r\n" + crlfArmor + "\r\n--mix--\r\n",
		},
		{
			name: "HTML only",
			raw:  header + "Content-Type: text/html\r\n\r\n<p>" + crlfArmor + "</p>\r\n",
		},
		{
			name: "no message",
			raw:  header + "Content-Type: text/plain\r\n\r\nLunch on Friday?\r\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := string(PGPMessage([]byte(test.raw))); got != test.want {
				t.Fatalf("PGPMessage() = %q, want %q", got, test.want)
			}
		})
	}
}
