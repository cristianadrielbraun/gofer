// Command benchdemo serves invented demo data for scripts/bench-ui.cjs: an
// IMAP server holding one mailbox of made-up mail, and an HTTP server with a
// calendar feed and a contacts file. Everything is generated from a fixed
// seed, so every run sees the same people, subjects and conversations, with
// dates counted back from the start of the current day.
//
// It listens on 127.0.0.1 only, accepts the password over plain text, and
// keeps everything in memory. When both servers are ready it prints one JSON
// line with their ports and the sign-in details, then serves until killed.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

const (
	userAddress  = "robin@example.com"
	userName     = "Robin Example"
	userPassword = "demo-password"
)

// LongThreadSubject and the sizes below are what bench-ui.cjs looks for: it
// opens the longest conversation by this subject.
const longThreadSubject = "Team offsite planning"

var firstNames = []string{"Maya", "Noah", "Lena", "Omar", "Iris", "Tomas", "Ava", "Jonas", "Priya", "Leo", "Sofia", "Kenji", "Nora", "Felix", "Amara", "Diego", "Hana", "Elias", "Zoe", "Ravi"}
var lastNames = []string{"Chen", "Patel", "Fischer", "Haddad", "Moreau", "Silva", "Novak", "Berg", "Okafor", "Rossi", "Tanaka", "Lund", "Costa", "Weber", "Nakamura", "Duarte"}
var topics = []string{"Garden club schedule", "Bike repair", "Recipe swap", "Trip to the coast", "Office move", "Book circle", "Quarterly budget review", "Website refresh", "Lunch on Friday?", "Volunteer rota", "Photo walk", "Choir rehearsal", "Apartment viewing", "Conference travel", "Board game night", "Kitchen renovation", "Running club", "Newsletter draft", "Invoice question", "Holiday plans"}
var sentences = []string{
	"I went through the venue list again and the riverside hall still looks like the best fit for the group.",
	"Catering confirmed they can do the vegetarian menu if we send final numbers by Thursday.",
	"Can someone check whether the projector in the small room works with a laptop over HDMI?",
	"I moved the schedule into the shared sheet so everyone can add their sessions there.",
	"The bus company wants a deposit this week, I can cover it and we settle afterwards.",
	"Thanks for the quick reply, that answers most of my questions.",
	"Let me know if Tuesday afternoon works better for you than Monday morning.",
	"I attached the notes from last time so we don't repeat the same discussion.",
	"The new opening hours start next month, so we may need to move the meeting.",
	"Could you send me the final numbers before the end of the week?",
	"I'll bring the spare chairs and the extension cord, someone else please bring snacks.",
	"Here is the short summary: we agreed on the plan, the dates are still open.",
}

type person struct{ name, address string }

// literal is an IMAP literal over a byte slice.
type literal struct{ *bytes.Reader }

func (l literal) Size() int64 { return int64(l.Len()) }

func main() {
	imapPort := flag.Int("imap-port", 0, "IMAP port on 127.0.0.1 (0 picks a free one)")
	httpPort := flag.Int("http-port", 0, "HTTP port on 127.0.0.1 (0 picks a free one)")
	messages := flag.Int("messages", 3000, "messages in INBOX")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("benchdemo: ")

	rng := rand.New(rand.NewPCG(20261213, 1))
	people := makePeople(rng)
	today := time.Now().UTC().Truncate(24 * time.Hour)

	user := imapmemserver.NewUser(userAddress, userPassword)
	for _, box := range []struct {
		name string
		use  goimap.MailboxAttr
	}{{"INBOX", ""}, {"Archive", goimap.MailboxAttrArchive}, {"Drafts", goimap.MailboxAttrDrafts}, {"Sent", goimap.MailboxAttrSent}, {"Junk", goimap.MailboxAttrJunk}, {"Trash", goimap.MailboxAttrTrash}} {
		var options *goimap.CreateOptions
		if box.use != "" {
			options = &goimap.CreateOptions{SpecialUse: []goimap.MailboxAttr{box.use}}
		}
		if err := user.Create(box.name, options); err != nil {
			log.Fatalf("create %s: %v", box.name, err)
		}
	}
	threads := fillMailbox(user, "INBOX", rng, people, today, *messages, true)
	fillMailbox(user, "Archive", rng, people, today.Add(-90*24*time.Hour), 300, false)
	fillMailbox(user, "Sent", rng, people, today, 200, false)
	fillMailbox(user, "Trash", rng, people, today, 20, false)

	mem := imapmemserver.New()
	mem.AddUser(user)
	imapListener := listen(*imapPort)
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}},
		InsecureAuth: true,
	})
	go func() { log.Fatal(server.Serve(imapListener)) }()

	calendar := calendarFeed(rng, people, today)
	contacts := contactsFile(people)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /calendar.ics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		_, _ = w.Write(calendar)
	})
	mux.HandleFunc("GET /contacts.vcf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		_, _ = w.Write(contacts)
	})
	httpListener := listen(*httpPort)
	go func() { log.Fatal(http.Serve(httpListener, mux)) }()

	ready := map[string]any{
		"imapPort":          imapListener.Addr().(*net.TCPAddr).Port,
		"httpPort":          httpListener.Addr().(*net.TCPAddr).Port,
		"address":           userAddress,
		"name":              userName,
		"password":          userPassword,
		"inboxMessages":     *messages,
		"inboxThreads":      threads,
		"longThreadSubject": longThreadSubject,
	}
	if err := json.NewEncoder(os.Stdout).Encode(ready); err != nil {
		log.Fatal(err)
	}
	select {}
}

func listen(port int) net.Listener {
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		log.Fatal(err)
	}
	return listener
}

func makePeople(rng *rand.Rand) []person {
	var people []person
	seen := map[string]bool{}
	for len(people) < 120 {
		first := firstNames[rng.IntN(len(firstNames))]
		last := lastNames[rng.IntN(len(lastNames))]
		domain := []string{"example.com", "example.org", "example.net"}[rng.IntN(3)]
		address := strings.ToLower(first+"."+last) + "@" + domain
		if seen[address] {
			continue
		}
		seen[address] = true
		people = append(people, person{first + " " + last, address})
	}
	return people
}

// threadSizes spreads count messages over conversations: one of 100
// messages, one of 60, a few of 10 to 30, and the rest of one to five, as
// an ordinary inbox has. Without long, the conversations are all short.
func threadSizes(rng *rand.Rand, count int, long bool) []int {
	var sizes []int
	if long {
		sizes = []int{100, 60, 30, 20, 12, 10}
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	for total < count {
		size := 1
		switch roll := rng.IntN(10); {
		case roll >= 9:
			size = 4 + rng.IntN(2)
		case roll >= 7:
			size = 2 + rng.IntN(2)
		}
		size = min(size, count-total)
		sizes = append(sizes, size)
		total += size
	}
	return sizes
}

// fillMailbox appends count invented messages to mailbox, grouped into
// conversations, the newest on newest and the rest going back about three
// months. It returns how many conversations it made.
func fillMailbox(user *imapmemserver.User, mailbox string, rng *rand.Rand, people []person, newest time.Time, count int, long bool) int {
	sizes := threadSizes(rng, count, long)
	me := person{userName, userAddress}
	// The conversations are spread evenly over about three months.
	step := 90 * 24 * time.Hour / time.Duration(len(sizes))
	for thread, size := range sizes {
		topic := topics[thread%len(topics)]
		if long && thread == 0 {
			topic = longThreadSubject
		}
		topic = fmt.Sprintf("%s %d", topic, thread)
		// The long conversations are the newest, so the bench finds them near
		// the top of the list.
		last := newest.Add(-time.Duration(thread) * step)
		cast := []person{people[rng.IntN(len(people))], people[rng.IntN(len(people))], people[rng.IntN(len(people))]}
		for i := 0; i < size; i++ {
			from, to := cast[i%len(cast)], me
			if mailbox == "Sent" {
				from, to = me, cast[i%len(cast)]
			}
			date := last.Add(-time.Duration(size-1-i) * 37 * time.Minute)
			raw := message(rng, mailbox, thread, i, topic, from, to, cast, date)
			var flags []goimap.Flag
			if mailbox != "INBOX" || rng.IntN(8) != 0 {
				flags = append(flags, goimap.FlagSeen)
			}
			if rng.IntN(25) == 0 {
				flags = append(flags, goimap.FlagFlagged)
			}
			options := &goimap.AppendOptions{Flags: flags, Time: date}
			if _, err := user.Append(mailbox, literal{bytes.NewReader(raw)}, options); err != nil {
				log.Fatalf("append to %s: %v", mailbox, err)
			}
		}
	}
	return len(sizes)
}

func message(rng *rand.Rand, mailbox string, thread, index int, topic string, from, to person, cast []person, date time.Time) []byte {
	id := func(i int) string { return fmt.Sprintf("<%s-%d-%d@example.com>", strings.ToLower(mailbox), thread, i) }
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s <%s>\r\nTo: %s <%s>\r\n", from.name, from.address, to.name, to.address)
	if rng.IntN(4) == 0 {
		cc := cast[(index+1)%len(cast)]
		fmt.Fprintf(&b, "Cc: %s <%s>\r\n", cc.name, cc.address)
	}
	subject := topic
	if index > 0 {
		subject = "Re: " + topic
		fmt.Fprintf(&b, "In-Reply-To: %s\r\nReferences: %s %s\r\n", id(index-1), id(0), id(index-1))
	}
	fmt.Fprintf(&b, "Subject: %s\r\nDate: %s\r\nMessage-ID: %s\r\nMIME-Version: 1.0\r\n", subject, date.Format(time.RFC1123Z), id(index))
	body := htmlBody(rng, index, from, cast)
	if rng.IntN(6) != 0 {
		fmt.Fprintf(&b, "Content-Type: text/html; charset=utf-8\r\n\r\n%s", body)
		return b.Bytes()
	}
	// Some messages carry a small attachment, so lists show the paperclip.
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=part\r\n\r\n--part\r\nContent-Type: text/html; charset=utf-8\r\n\r\n%s\r\n", body)
	fmt.Fprintf(&b, "--part\r\nContent-Type: text/plain; name=notes-%d.txt\r\nContent-Disposition: attachment; filename=notes-%d.txt\r\n\r\n%s\r\n--part--\r\n", thread, thread, sentences[thread%len(sentences)])
	return b.Bytes()
}

func htmlBody(rng *rand.Rand, index int, from person, cast []person) string {
	var b strings.Builder
	b.WriteString(`<html><body style="font-family:Arial,sans-serif;font-size:14px"><p>Hi all,</p>`)
	for range 2 + rng.IntN(3) {
		fmt.Fprintf(&b, "<p>%s</p>", sentences[rng.IntN(len(sentences))])
	}
	fmt.Fprintf(&b, "<p>Thanks,<br>%s</p>", strings.Fields(from.name)[0])
	// Replies quote a few earlier messages, as mail apps do.
	quotes := min(index, 3)
	for q := range quotes {
		fmt.Fprintf(&b, `<blockquote style="border-left:2px solid #ccc;padding-left:8px;margin-left:4px"><p>%s wrote:</p><p>%s</p>`, cast[q%len(cast)].name, sentences[(index+q)%len(sentences)])
	}
	b.WriteString(strings.Repeat("</blockquote>", quotes))
	b.WriteString("</body></html>")
	return b.String()
}

// calendarFeed makes about 250 events from 60 days back to 60 days ahead,
// with all-day events and a weekly series among them.
func calendarFeed(rng *rand.Rand, people []person, today time.Time) []byte {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\r\n", args...) }
	stamp := today.Format("20060102T150405Z")
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//Gofer//benchdemo//EN")
	line("X-WR-CALNAME:Team")
	titles := []string{"Planning meeting", "Design review", "1:1", "Lunch with the team", "Dentist", "Release check", "Customer call", "Workshop", "Yoga", "Board game night"}
	places := []string{"Room 2", "Riverside hall", "Video call", "Cafe on the corner", ""}
	n := 0
	for day := -60; day <= 60; day++ {
		date := today.AddDate(0, 0, day)
		if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
			continue
		}
		for range 1 + rng.IntN(3) {
			n++
			start := date.Add(time.Duration(8+rng.IntN(9))*time.Hour + time.Duration(rng.IntN(2)*30)*time.Minute)
			end := start.Add(time.Duration(1+rng.IntN(3)) * 30 * time.Minute)
			line("BEGIN:VEVENT")
			line("UID:bench-%d@example.com", n)
			line("DTSTAMP:%s", stamp)
			line("DTSTART:%s", start.Format("20060102T150405Z"))
			line("DTEND:%s", end.Format("20060102T150405Z"))
			line("SUMMARY:%s", titles[rng.IntN(len(titles))])
			if place := places[rng.IntN(len(places))]; place != "" {
				line("LOCATION:%s", place)
			}
			line("ORGANIZER;CN=%s:mailto:%s", people[n%len(people)].name, people[n%len(people)].address)
			line("END:VEVENT")
		}
		if rng.IntN(12) == 0 {
			n++
			line("BEGIN:VEVENT")
			line("UID:bench-%d@example.com", n)
			line("DTSTAMP:%s", stamp)
			line("DTSTART;VALUE=DATE:%s", date.Format("20060102"))
			line("DTEND;VALUE=DATE:%s", date.AddDate(0, 0, 1+rng.IntN(3)).Format("20060102"))
			line("SUMMARY:%s", []string{"Conference", "Holiday", "Team offsite", "Moving day"}[rng.IntN(4)])
			line("END:VEVENT")
		}
	}
	monday := today.AddDate(0, 0, -int(today.Weekday()+6)%7-56).Add(9*time.Hour + 30*time.Minute)
	line("BEGIN:VEVENT")
	line("UID:bench-weekly@example.com")
	line("DTSTAMP:%s", stamp)
	line("DTSTART:%s", monday.Format("20060102T150405Z"))
	line("DTEND:%s", monday.Add(15*time.Minute).Format("20060102T150405Z"))
	line("RRULE:FREQ=WEEKLY;COUNT=20")
	line("SUMMARY:Weekly stand-up")
	line("END:VEVENT")
	line("END:VCALENDAR")
	return []byte(b.String())
}

// contactsFile has one vCard per invented person.
func contactsFile(people []person) []byte {
	var b strings.Builder
	for i, p := range people {
		first, last, _ := strings.Cut(p.name, " ")
		fmt.Fprintf(&b, "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:%s\r\nN:%s;%s;;;\r\nEMAIL;TYPE=INTERNET:%s\r\nTEL;TYPE=CELL:+1 555 01%02d\r\nORG:%s\r\nEND:VCARD\r\n",
			p.name, last, first, p.address, i%100, []string{"Northwind", "Riverside Club", "Example Labs", ""}[i%4])
	}
	return []byte(b.String())
}
