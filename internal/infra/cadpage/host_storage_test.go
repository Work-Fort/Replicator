// SPDX-License-Identifier: Apache-2.0

package cadpage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// browserStorage matches the names of the browser's storage APIs, also in brackets.
var browserStorage = regexp.MustCompile(
	`\b(?:localStorage|sessionStorage|indexedDB|webkitIndexedDB|mozIndexedDB|msIndexedDB|caches|cookieStore|openDatabase)\b` +
		`|\bdocument\s*(?:\??\.\s*cookie\b|(?:\?\.\s*)?\[\s*['"` + "`" + `]cookie['"` + "`" + `]\s*\])`)

// storageUses returns every use of browser storage in a file, as "file:line: use".
func storageUses(file, source string) []string {
	var uses []string
	for _, m := range browserStorage.FindAllStringIndex(source, -1) {
		line := 1 + strings.Count(source[:m[0]], "\n")
		uses = append(uses, fmt.Sprintf("%s:%d: %s", file, line, source[m[0]:m[1]]))
	}
	return uses
}

// The page is shown inside Scope's web views, which can be reset at any time and
// share nothing between devices. So it must keep nothing in the browser.
func TestHostNoBrowserStorage(t *testing.T) {
	t.Run("host files", func(t *testing.T) {
		scanned := 0
		err := filepath.WalkDir("host", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scanned++
			for _, use := range storageUses(path, string(source)) {
				t.Errorf("%s: browser storage is banned in WorkFort web UIs", use)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if scanned == 0 {
			t.Error("no host files were scanned")
		}
	})

	t.Run("matcher", func(t *testing.T) {
		for _, line := range []string{
			`localStorage.setItem("a", "b")`,
			`window.sessionStorage`,
			`window['localStorage']`,
			`window["sessionStorage"]`,
			"window[`indexedDB`]",
			`window.webkitIndexedDB`,
			`window.mozIndexedDB`,
			`window.msIndexedDB`,
			`await caches.open("a")`,
			`cookieStore.get("a")`,
			`openDatabase("a", "1", "a", 1)`,
			`document.cookie = "a=b"`,
			`document?.cookie`,
			"document\n  .cookie",
			`document['cookie']`,
			`document?.["cookie"]`,
		} {
			uses := storageUses("a.js", "// first\n"+line+"\n")
			if len(uses) != 1 || !strings.HasPrefix(uses[0], "a.js:2: ") {
				t.Errorf("%q: got %q, want one use on line 2", line, uses)
			}
		}
		if uses := storageUses("a.js", `cached(cookies, document.title, storageUsage)`); len(uses) != 0 {
			t.Errorf("harmless names: got %q", uses)
		}
	})
}
