package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestClassesUseTheImportantSuffix keeps Tailwind's important marker at the
// end of a class (max-lg:h-dvh!), never in front (max-lg:!h-dvh). v2's
// components merge their classes with TwMerge, which rewrites the front
// form to the end form, while Tailwind builds its CSS from these files: a
// class written with the marker in front gets no CSS once a component
// merged it, as the compose dialog's panel did.
func TestClassesUseTheImportantSuffix(t *testing.T) {
	literal := regexp.MustCompile("\"[^\"\\n]*\"|`[^`]*`")
	frontMarker := regexp.MustCompile(`^(?:[^\s!]*:)?![a-z\[-]`)
	var files []string
	for _, pattern := range []string{"*.templ", "*.go", "../../components/*/*.templ", "../../components/*/*.go"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_templ.go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range literal.FindAllString(string(source), -1) {
			for _, class := range strings.Fields(strings.Trim(text, "\"`")) {
				if frontMarker.MatchString(class) && !strings.HasPrefix(class, "!=") {
					t.Errorf("%s: %q has the important marker in front; write it at the end", file, class)
				}
			}
		}
	}
}

// TestClassesUseArbitraryVariables keeps classes that screens pass to the
// components in the [var(--name)] form (max-h-[var(--available-height)]),
// never the shorter (--name) one. TwMerge doesn't know the shorter form, so
// it keeps the component's own class beside it, and that one may win: the
// account menu stayed 300px tall with room for more.
func TestClassesUseArbitraryVariables(t *testing.T) {
	literal := regexp.MustCompile("\"[^\"\\n]*\"|`[^`]*`")
	shorthand := regexp.MustCompile(`^(?:[^\s]*:)?[a-z-]+-\(--[^)]*\)!?$`)
	files, err := filepath.Glob("*.templ")
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, more...) {
		if strings.HasSuffix(file, "_templ.go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range literal.FindAllString(string(source), -1) {
			for _, class := range strings.Fields(strings.Trim(text, "\"`")) {
				if shorthand.MatchString(class) {
					t.Errorf("%s: %q uses the (--name) form; write [var(--name)]", file, class)
				}
			}
		}
	}
}
