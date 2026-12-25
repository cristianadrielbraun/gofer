package models

import (
	"testing"
	"time"
)

func TestParseKeepContent(t *testing.T) {
	for _, c := range []struct {
		value string
		want  KeepContent
		ok    bool
	}{
		{"", KeepContentWhenOpened, true},
		{"all", KeepContentAll, true},
		{" days:90 ", KeepContentDays(90), true},
		{"days:30", KeepContentDays(30), true},
		{"days:365", KeepContentDays(365), true},
		{"days:7", KeepContentWhenOpened, false},
		{"days:-30", KeepContentWhenOpened, false},
		{"days:abc", KeepContentWhenOpened, false},
		{"ALL", KeepContentWhenOpened, false},
	} {
		got, ok := ParseKeepContent(c.value)
		if got != c.want || ok != c.ok {
			t.Errorf("%q: %q %v, want %q %v", c.value, got, ok, c.want, c.ok)
		}
	}
}

func TestKeepContentLevels(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	if since := KeepContentDays(30).Since(now); !since.Equal(time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("30 days since %v", since)
	}
	if since := KeepContentAll.Since(now); !since.IsZero() {
		t.Fatalf("all since %v, want the zero time", since)
	}
	if KeepContentWhenOpened.KeepsAhead() || !KeepContentDays(90).KeepsAhead() || !KeepContentAll.KeepsAhead() {
		t.Fatal("only the day windows and all keep mail ahead of time")
	}
	ranks := []KeepContent{KeepContentWhenOpened, KeepContentDays(30), KeepContentDays(90), KeepContentDays(365), KeepContentAll}
	for i := 1; i < len(ranks); i++ {
		if ranks[i-1].Rank() >= ranks[i].Rank() {
			t.Errorf("%q ranks %d, not below %q at %d", ranks[i-1], ranks[i-1].Rank(), ranks[i], ranks[i].Rank())
		}
	}
}

func TestFolderKeepsContent(t *testing.T) {
	for _, c := range []struct {
		role, sharedRole string
		choice           FolderKeepContent
		want             bool
	}{
		{"inbox", "", FolderKeepContentAccount, true},
		{"custom", "", FolderKeepContentAccount, true},
		{"spam", "", FolderKeepContentAccount, false},
		{"junk", "", FolderKeepContentAccount, false},
		{"trash", "", FolderKeepContentAccount, false},
		{"custom", "junk", FolderKeepContentAccount, false},
		{"custom", "inbox", FolderKeepContentAccount, true},
		{"trash", "", FolderKeepContentOn, true},
		{"inbox", "", FolderKeepContentOff, false},
	} {
		if got := FolderKeepsContent(c.role, c.sharedRole, c.choice); got != c.want {
			t.Errorf("%s (%q in a shared mailbox) with %q keeps: %v, want %v", c.role, c.sharedRole, c.choice, got, c.want)
		}
	}
	if _, ok := ParseFolderKeepContent("sometimes"); ok {
		t.Fatal("unknown folder choice accepted")
	}
}

func TestParseKeepOpened(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  KeepOpened
		ok    bool
		days  int
	}{
		{"", KeepOpenedAlways, true, 0},
		{"days:30", KeepOpenedDays(30), true, 30},
		{" days:365 ", KeepOpenedDays(365), true, 365},
		{"days:1", KeepOpenedAlways, false, 0},
		{"all", KeepOpenedAlways, false, 0},
		{"never", KeepOpenedAlways, false, 0},
	} {
		got, ok := ParseKeepOpened(test.value)
		if got != test.want || ok != test.ok || got.Days() != test.days {
			t.Errorf("ParseKeepOpened(%q) = %q, %v, %d days; want %q, %v, %d", test.value, got, ok, got.Days(), test.want, test.ok, test.days)
		}
	}
	if got := KeepOpenedDays(30).Before(now); !got.Equal(now.AddDate(0, 0, -30)) {
		t.Errorf("30 days before %v = %v", now, got)
	}
}
