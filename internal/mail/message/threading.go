package message

import (
	"bufio"
	"bytes"
	"net/textproto"
	"regexp"
	"strings"
)

var msgIDPattern = regexp.MustCompile(`<([^<>]+)>`)

func NormalizeMessageID(value string) string {
	value = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(value, "\r", " "), "\n", " "))
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "<") && strings.Contains(value, ">") {
		value = strings.TrimSpace(value[1:strings.Index(value, ">")])
	}
	value = strings.Trim(value, " \t<>")
	if value == "" || strings.ContainsAny(value, " <>") || !strings.Contains(value, "@") {
		return ""
	}

	at := strings.LastIndex(value, "@")
	if at > 1 && strings.HasPrefix(value, "\"") && strings.HasSuffix(value[:at], "\"") {
		local := strings.Trim(value[:at], "\"")
		local = strings.ReplaceAll(local, `\\`, `\`)
		local = strings.ReplaceAll(local, `\"`, `"`)
		value = local + value[at:]
	}
	return value
}

func ParseMessageIDs(header string) []string {
	var ids []string
	seen := make(map[string]bool)
	for _, match := range msgIDPattern.FindAllStringSubmatch(header, -1) {
		id := NormalizeMessageID(match[1])
		if id != "" && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	if len(ids) == 0 {
		id := NormalizeMessageID(header)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func ThreadReferences(references, inReplyTo string) []string {
	ids := ParseMessageIDs(references)
	if replyIDs := ParseMessageIDs(inReplyTo); len(replyIDs) > 0 {
		replyID := replyIDs[0]
		if len(ids) == 0 || ids[len(ids)-1] != replyID {
			seen := false
			for _, id := range ids {
				if id == replyID {
					seen = true
					break
				}
			}
			if !seen {
				ids = append(ids, replyID)
			}
		}
	}
	return ids
}

func FormatReferences(parentReferences, parentMessageID string) string {
	ids := ThreadReferences(parentReferences, "")
	parentID := NormalizeMessageID(parentMessageID)
	if parentID != "" {
		seen := false
		for _, id := range ids {
			if id == parentID {
				seen = true
				break
			}
		}
		if !seen {
			ids = append(ids, parentID)
		}
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "<"+id+">")
	}
	return strings.Join(parts, " ")
}

func ParseThreadHeaders(raw []byte) (inReplyTo string, references string) {
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw)))
	header, err := reader.ReadMIMEHeader()
	if err != nil {
		return "", ""
	}
	if ids := ParseMessageIDs(header.Get("In-Reply-To")); len(ids) > 0 {
		inReplyTo = ids[0]
	}
	references = header.Get("References")
	return inReplyTo, references
}

// ParseListID reads the List-Id header from raw header lines.
func ParseListID(raw []byte) string {
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw)))
	header, err := reader.ReadMIMEHeader()
	if err != nil && len(header) == 0 {
		return ""
	}
	return CleanListID(header.Get("List-Id"))
}

// CleanListID decodes a List-Id header value and puts it on one line, the
// way rules match it.
func CleanListID(value string) string {
	return collapseSpaces(DecodeHeader(strings.TrimSpace(value)))
}

// BaseSubject returns subject in lower case without the words that mark
// replies and forwards, so that a message and its replies have the same one.
// A subject can hold any number of them, so a step only looks at its two ends.
func BaseSubject(subject string) string {
	s := collapseSpaces(subject)
	for {
		prev := s
		s = strings.TrimSpace(s)
		for len(s) >= 5 && strings.EqualFold(s[len(s)-5:], "(fwd)") {
			s = strings.TrimSpace(s[:len(s)-5])
		}
		lower := lowerSubjectStart(s)
		if strings.HasPrefix(lower, "[fwd:") && strings.HasSuffix(s, "]") {
			s = strings.TrimSpace(s[5 : len(s)-1])
			continue
		}
		for strings.HasPrefix(s, "[") {
			end := strings.Index(s, "]")
			if end < 0 || strings.TrimSpace(s[end+1:]) == "" {
				break
			}
			s = strings.TrimSpace(s[end+1:])
			lower = lowerSubjectStart(s)
		}
		if n := replySubjectPrefixLen(lower); n > 0 {
			s = strings.TrimSpace(s[n:])
		} else if rest, ok := cutChineseSubjectPrefix(s); ok {
			s = strings.TrimSpace(rest)
		} else {
			// Found in s, not in lower: some letters change size in lower
			// case, so a place in one isn't the same place in the other.
			idx := strings.Index(s, ":")
			if idx > 2 && (strings.HasPrefix(lower, "re[") || strings.HasPrefix(lower, "fw[")) {
				s = strings.TrimSpace(s[idx+1:])
			}
		}
		if s == prev {
			break
		}
	}
	return strings.ToLower(collapseSpaces(s))
}

// lowerSubjectStart returns the start of s in lower case. It is enough to tell
// every prefix below, whose letters can take four bytes each in s.
func lowerSubjectStart(s string) string {
	return strings.ToLower(s[:min(len(s), 32)])
}

func IsReplyOrForwardSubject(subject string) bool {
	s := strings.ToLower(strings.TrimSpace(subject))
	_, chinese := cutChineseSubjectPrefix(s)
	return replySubjectPrefixLen(s) > 0 || strings.HasSuffix(s, "(fwd)") || strings.HasPrefix(s, "[fwd:") || strings.HasPrefix(s, "re[") || strings.HasPrefix(s, "fw[") || chinese
}

// Mail programs mark replies and forwards with words in the writer's
// language: "AW:" and "WG:" in German, "SV:" and "VS:" in the Nordic
// languages, "Antw:" and "Doorst:" in Dutch, "RES:" and "ENC:" in
// Portuguese, "RV:" (a forward) in Spanish, "TR:" in French, "Odp:" in
// Polish and "Rif:" in Italian.
var replySubjectPrefixes = []string{"re:", "fw:", "fwd:", "aw:", "wg:", "sv:", "vs:", "antw:", "doorst:", "res:", "enc:", "rv:", "tr:", "odp:", "rif:"}

// replySubjectPrefixLen is the length of the reply or forward prefix that
// lower, a lowercase subject, starts with, or 0 when it has none.
func replySubjectPrefixLen(lower string) int {
	for _, prefix := range replySubjectPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return len(prefix)
		}
	}
	return 0
}

// Chinese mail programs mark a reply with 回复 or 答复 and a forward with
// 转发, followed by an ASCII or a full-width colon.
var chineseSubjectPrefixes = []string{"回复:", "回复：", "答复:", "答复：", "转发:", "转发："}

func cutChineseSubjectPrefix(s string) (string, bool) {
	for _, prefix := range chineseSubjectPrefixes {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			return rest, true
		}
	}
	return s, false
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
