package webclient

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The management console is wired together from four places that the compiler
// cannot check against each other: the route table in handler.go, the script
// tags in index.html, the element ids the script looks up, and the ids the page
// declares. A typo in any one of them is a runtime null dereference or a silent
// 404, so each seam is asserted here.

var (
	webRoutePattern  = regexp.MustCompile(`case "(/web/[^"]+)":\s*\n\s*filename, contentType = "(assets/[^"]+)"`)
	scriptTagPattern = regexp.MustCompile(`<script src="(/web/[^"]+)"`)
	lookupPattern    = regexp.MustCompile(`el\("([a-z0-9-]+)"\)`)
	declaredID       = regexp.MustCompile(`id="(admin-console-[a-z0-9-]+)"`)
	ariaRefPattern   = regexp.MustCompile(`aria-(?:labelledby|describedby)="([^"]+)"`)
	inlineScriptHits = []string{"innerHTML", "eval(", "document.write", "<script", "onclick=", "onerror=", "javascript:"}
)

func readShippedAsset(t *testing.T, name string) string {
	t.Helper()
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		t.Fatalf("shipped asset %s: %v", name, err)
	}
	return string(data)
}

func TestAdminConsoleAssetIsRoutedAndReferenced(t *testing.T) {
	page := readShippedAsset(t, "index.html")
	routes, err := os.ReadFile("handler.go")
	if err != nil {
		t.Fatalf("route table: %v", err)
	}
	routed := map[string]bool{}
	for _, match := range webRoutePattern.FindAllStringSubmatch(string(routes), -1) {
		routed[match[1]] = true
	}
	if len(routed) < 15 {
		t.Fatalf("route table parse found only %d assets; the case shape changed and this gate is now blind", len(routed))
	}
	referenced := map[string]bool{}
	for _, match := range scriptTagPattern.FindAllStringSubmatch(page, -1) {
		referenced[match[1]] = true
	}
	if !referenced["/web/admin-console.js"] {
		t.Fatal("index.html does not load /web/admin-console.js")
	}
	for path := range referenced {
		if !strings.HasSuffix(path, ".js") {
			continue
		}
		if !routed[path] {
			t.Fatalf("%s is loaded by index.html but has no route in handler.go", path)
		}
	}
	for path := range routed {
		if !strings.HasSuffix(path, ".js") || referenced[path] {
			continue
		}
		t.Fatalf("%s is routed in handler.go but no page loads it", path)
	}
}

func TestAdminConsoleAssetAvoidsInlineScriptAndRawHTML(t *testing.T) {
	script := readShippedAsset(t, "admin-console.js")
	for _, hit := range inlineScriptHits {
		if strings.Contains(script, hit) {
			t.Fatalf("admin-console.js contains %q; the page CSP is script-src 'self' with no inline allowance", hit)
		}
	}
}

func TestAdminConsoleAssetIdsMatchThePage(t *testing.T) {
	page := readShippedAsset(t, "index.html")
	script := readShippedAsset(t, "admin-console.js")
	declared := map[string]bool{}
	for _, match := range declaredID.FindAllStringSubmatch(page, -1) {
		declared[match[1]] = true
	}
	if len(declared) < 60 {
		t.Fatalf("index.html declares only %d admin-console ids; the page markup changed and this gate is now blind", len(declared))
	}
	labelled := map[string]bool{}
	for _, match := range ariaRefPattern.FindAllStringSubmatch(page, -1) {
		for _, token := range strings.Fields(match[1]) {
			labelled[token] = true
		}
	}
	used := map[string]bool{}
	for _, match := range lookupPattern.FindAllStringSubmatch(script, -1) {
		id := "admin-console-" + match[1]
		used[id] = true
		if !declared[id] {
			t.Fatalf("admin-console.js looks up #%s, which index.html does not declare", id)
		}
	}
	for id := range declared {
		if used[id] || labelled[id] {
			continue
		}
		t.Fatalf("index.html declares #%s but neither the script nor an aria reference uses it", id)
	}
}

func TestAdminConsoleAssetEnumerationsAreFrozen(t *testing.T) {
	script := readShippedAsset(t, "admin-console.js")
	for _, name := range []string{"NEXT_STATUS", "STATUS_LABEL", "ROLE_LABEL"} {
		if !strings.Contains(script, "static get "+name+"()") {
			t.Fatalf("admin-console.js no longer exposes the static enumeration %s", name)
		}
	}
	for _, status := range []string{"active", "frozen", "departed"} {
		if !strings.Contains(script, status) {
			t.Fatalf("admin-console.js does not mention the person status %q", status)
		}
	}
	for _, role := range []string{"group_admin", "organization_admin"} {
		if !strings.Contains(script, role) {
			t.Fatalf("admin-console.js does not mention the administrator role %q", role)
		}
	}
}

// node --check only proves the file parses. It says nothing about whether the
// console renders, talks to a live stack, or is authorized to do so.
func TestAdminConsoleAssetParses(t *testing.T) {
	node := os.Getenv("IM_TEST_BROWSER_NODE")
	if node == "" {
		t.Skip("set IM_TEST_BROWSER_NODE to syntax-check the web assets")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "--check", "assets/admin-console.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --check assets/admin-console.js: %v: %s", err, output)
	}
}
