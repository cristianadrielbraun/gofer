package message

import "testing"

// A reply to a sender whose name holds a comma, an "@" or a colon used to
// fail with "Please enter at least one recipient." (#94): the name went into
// the To field unquoted.
func TestFormatAddressReadsBackAsTheSameAddress(t *testing.T) {
	for _, tc := range []struct {
		name, address, want string
	}{
		{"Ana Ruiz", "ana@example.com", "Ana Ruiz <ana@example.com>"},
		{"Ruiz, Ana", "ana@example.com", `"Ruiz, Ana" <ana@example.com>`},
		{"ana@example.com", "ana@example.com", "ana@example.com"},
		{"ANA@example.com", "ana@example.com", "ana@example.com"},
		{"ventas@example.com", "ana@example.com", `"ventas@example.com" <ana@example.com>`},
		{"Tienda: Avisos", "avisos@example.com", `"Tienda: Avisos" <avisos@example.com>`},
		{`Say "hi" \ there`, "hi@example.com", `"Say \"hi\" \\ there" <hi@example.com>`},
		{"José Núñez", "jose@example.com", "José Núñez <jose@example.com>"},
		{"", "ana@example.com", "ana@example.com"},
		{"Ana", "", ""},
		{"", "ana, sam@example.com", `"ana, sam"@example.com`},
		{"ana, sam@example.com", "ana, sam@example.com", `"ana, sam"@example.com`},
		{"Ana Ruiz", "ana@example.org, sam@example.com", `Ana Ruiz <"ana@example.org, sam"@example.com>`},
		{"Ana Ruiz", `say "hi" \ there@example.com`, `Ana Ruiz <"say \"hi\" \\ there"@example.com>`},
		{"", "ana..ruiz@example.com", `"ana..ruiz"@example.com`},
	} {
		got := FormatAddress(tc.name, tc.address)
		if got != tc.want {
			t.Fatalf("FormatAddress(%q, %q) = %q, want %q", tc.name, tc.address, got, tc.want)
		}
		if got == "" {
			continue
		}
		addrs, err := ParseAddressList(got)
		if err != nil || len(addrs) != 1 || addrs[0].Address != tc.address {
			t.Fatalf("ParseAddressList(%q) = %v, %v", got, addrs, err)
		}
	}
}

// The quotes go back only where they are missing, whatever the address holds.
func TestQuoteAddress(t *testing.T) {
	for _, tc := range []struct{ address, want string }{
		{"ana.ruiz+list@example.com", "ana.ruiz+list@example.com"},
		{"josé@example.com", "josé@example.com"},
		{"a b@example.com", `"a b"@example.com`},
		{`"a b"@example.com`, `"a b"@example.com`},
		{`"ana" , "sam"@example.com`, `"\"ana\" , \"sam\""@example.com`},
		{"not an address", "not an address"},
		{"@example.com", "@example.com"},
		{"", ""},
	} {
		if got := QuoteAddress(tc.address); got != tc.want {
			t.Fatalf("QuoteAddress(%q) = %q, want %q", tc.address, got, tc.want)
		}
	}
	for _, local := range []string{`"ana@example.org, x"`, `"ana>, <sam"`, `"a;b:c"`, `"(ana) sam"`, `"a\\b\"c"`} {
		first, err := ParseAddressList(local + "@example.com")
		if err != nil || len(first) != 1 {
			t.Fatalf("%s: %v, %v", local, first, err)
		}
		again, err := ParseAddressList(QuoteAddress(first[0].Address))
		if err != nil || len(again) != 1 || again[0].Address != first[0].Address {
			t.Fatalf("%s reads back as %v, %v", local, again, err)
		}
	}
}

func TestEnvelopeAddress(t *testing.T) {
	for _, tc := range []struct{ address, want string }{
		{"ana@example.com", "ana@example.com"},
		{"ana@[192.0.2.1]", "ana@[192.0.2.1]"},
		{"", ""},
		{"ana..ruiz.@example.com", "ana..ruiz.@example.com"},
		{"a. b@example.com", `"a. b"@example.com`},
		{"ana@example.org> ORCPT=rfc822;x@example.com", `"ana@example.org> ORCPT=rfc822;x"@example.com`},
		{"ana@example.com> NOTIFY=NEVER", ""},
		{"ana@example.com>", ""},
		{"ana> NOTIFY=NEVER", ""},
		{"ana\r\nDATA@example.com", ""},
	} {
		got, err := EnvelopeAddress(tc.address)
		if got != tc.want || (err != nil) != (tc.want == "" && tc.address != "") {
			t.Fatalf("EnvelopeAddress(%q) = %q, %v, want %q", tc.address, got, err, tc.want)
		}
	}
}

func TestParseAddressListReadsUnquotedNames(t *testing.T) {
	addrs, err := ParseAddressList("Tienda: Avisos <avisos@example.com>, ventas@example.com <ventas@example.com>, Ana [Ventas] <ana@example.com>")
	if err != nil {
		t.Fatalf("ParseAddressList: %v", err)
	}
	want := []struct{ name, address string }{
		{"Tienda: Avisos", "avisos@example.com"},
		{"ventas@example.com", "ventas@example.com"},
		{"Ana [Ventas]", "ana@example.com"},
	}
	if len(addrs) != len(want) {
		t.Fatalf("got %d addresses, want %d: %v", len(addrs), len(want), addrs)
	}
	for i, w := range want {
		if addrs[i].Name != w.name || addrs[i].Address != w.address {
			t.Fatalf("address %d = %q <%s>, want %q <%s>", i, addrs[i].Name, addrs[i].Address, w.name, w.address)
		}
	}

	for _, bad := range []string{"not an address", "Ana <not an address>", "ana@example.com, nobody"} {
		if _, err := ParseAddressList(bad); err == nil {
			t.Fatalf("ParseAddressList(%q) succeeded, want an error", bad)
		}
	}
}
