package handler

import (
	"archive/zip"
	"bytes"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

// longLine is a line of size bytes that is never held in memory.
type longLine struct{ size int }

func (l *longLine) Read(p []byte) (int, error) {
	if l.size == 0 {
		return 0, io.EOF
	}
	n := min(len(p), l.size)
	for i := range p[:n] {
		p[i] = 'a'
	}
	l.size -= n
	return n, nil
}

func TestMboxReaderDoesNotHoldALongLine(t *testing.T) {
	const size = 256 << 20
	for name, start := range map[string]string{
		"in a message":     "From juno@example.test\nSubject: Long\n\n",
		"starting one":     "From ",
		"in a loose file":  "Subject: Long\n\n",
		"of a single line": "",
	} {
		for _, keep := range []bool{false, true} {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			reader := newMboxReader(io.MultiReader(strings.NewReader(start), &longLine{size: size}, strings.NewReader("\n\nFrom robin@example.test\nSubject: Next\n\nBody\n")), 0)
			var last mboxMessage
			count := 0
			for {
				msg, err := reader.Next(keep)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				last = msg
				count++
			}
			runtime.ReadMemStats(&after)
			// A message is kept up to its largest size, in a buffer that
			// doubles as it grows.
			most := uint64(1 << 20)
			if keep {
				most = 5 * uint64(mailImportMaxMessageBytes)
			}
			if used := after.TotalAlloc - before.TotalAlloc; used > most {
				t.Errorf("%s, keep %t: took %d MiB", name, keep, used>>20)
			}
			if mbox := strings.HasPrefix(start, "From "); mbox && (count != 2 || keep && string(last.Raw) != "Subject: Next\n\nBody\n") || !mbox && (count != 1 || !last.TooLarge) {
				t.Errorf("%s, keep %t: %d messages, last %d bytes, too large %t", name, keep, count, len(last.Raw), last.TooLarge)
			}
		}
	}
}

// Lines are read in pieces. Where one piece ends must not change what the
// line means.
func TestMboxReaderReadsLinesAroundTheSizeOfAPiece(t *testing.T) {
	for _, size := range []int{mboxPieceBytes - 1, mboxPieceBytes, mboxPieceBytes + 1, 2 * mboxPieceBytes, 2*mboxPieceBytes + 7} {
		// Neither the "From " in the middle of a line nor the end of a long
		// one starts a message.
		long := strings.Repeat("a", size)
		first := "Subject: One\n\n" + long + "From here on.\n" + long + "\nFrom a line after a long one.\n"
		data := "From juno@example.test " + long + "\n" + first + "\nFrom robin@example.test\nSubject: Two\n\n>From " + long + "\n"
		messages := readMbox(t, data, 0)
		if len(messages) != 2 || string(messages[0].Raw) != first || string(messages[1].Raw) != "Subject: Two\n\nFrom "+long+"\n" {
			t.Fatalf("size %d: read %d messages", size, len(messages))
		}
		if messages[0].End != messages[1].Start || messages[1].End != int64(len(data)) || !strings.HasPrefix(data[messages[1].Start:], "From robin@") {
			t.Errorf("size %d: first ends at %d, second goes from %d to %d", size, messages[0].End, messages[1].Start, messages[1].End)
		}
	}
}

func TestMailImportRefusesAZipThatUnpacksToFarMore(t *testing.T) {
	entries := func(sizes ...uint64) (files []*zip.File) {
		for _, size := range sizes {
			files = append(files, &zip.File{FileHeader: zip.FileHeader{UncompressedSize64: size}})
		}
		return files
	}
	for _, test := range []struct {
		name  string
		files []*zip.File
		size  int64
		want  bool
	}{
		{"a small file that repeats itself", entries(1 << 30), 1 << 20, false},
		{"a large mailbox", entries(20<<30, 20<<30), 10 << 30, false},
		{"one huge file", entries(100 << 30), 100 << 20, true},
		{"many files", entries(1<<29, 1<<29, 1), 1 << 20, true},
		{"sizes past what adds up", entries(math.MaxUint64, 2), 1 << 20, true},
	} {
		if got := mailImportZipTooLarge(test.files, test.size); got != test.want {
			t.Errorf("%s: too large %t, want %t", test.name, got, test.want)
		}
	}

	// A ZIP that only says it holds that much is refused before it is read.
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.CreateRaw(&zip.FileHeader{Name: "Inbox.mbox", Method: zip.Deflate, UncompressedSize64: 1 << 40, CompressedSize64: 4})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write([]byte("mail"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	f := newMailExportFixture(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("files", "mail.zip")
	_, _ = part.Write(archive.Bytes())
	_ = form.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/mail/imports", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	f.h.handleUploadMailImport(rec, ownerRequest(req))
	if !strings.Contains(rec.Body.String(), "unpacks to far more than mail does") {
		t.Errorf("upload = %d %s", rec.Code, rec.Body.String())
	}
}
