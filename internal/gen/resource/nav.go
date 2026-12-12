package resource

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

const navPath = "web/src/lib/nav.gen.ts"

// PlanNav adds navigation for resources and pages with a marker.
// Removed contains paths that the caller will remove before it applies plan.
func PlanNav(root string, plan vfs.Plan, removed []string) (vfs.Plan, error) {
	web, err := hasWeb(root)
	if err != nil || !web {
		return plan, err
	}
	files, err := navRouteFiles(root, plan, removed)
	if err != nil {
		return vfs.Plan{}, err
	}
	items := make([]navItem, 0, len(files))
	hrefs := make(map[string]string)
	routes := make([]string, 0, len(files))
	for route := range files {
		routes = append(routes, route)
	}
	sort.Strings(routes)
	for _, route := range routes {
		file := files[route]
		path := "web/src/routes/" + route + "/+page.svelte"
		if route == "" {
			path = "web/src/routes/+page.svelte"
		}
		marker, err := parseNavMarker(path, file.page)
		if err != nil {
			return vfs.Plan{}, err
		}
		resource := route != "" && !strings.Contains(route, "/") && isResourceRoute(file.names)
		if marker == nil && !resource {
			continue
		}
		item := navItem{href: "/" + route, label: navLabel(route), order: 100}
		if marker != nil {
			href, label, err := markedNavRoute(route)
			if err != nil {
				return vfs.Plan{}, fmt.Errorf("rebuild navigation: %s:%d: %w\nTry: remove the marker or use a fixed route outside /admin", path, marker.line, err)
			}
			item.href, item.order = href, marker.order
			if !resource {
				item.label = label
			}
			if marker.label != "" {
				item.label = marker.label
			}
		}
		if previous, ok := hrefs[item.href]; ok {
			return vfs.Plan{}, fmt.Errorf("rebuild navigation: %s and %s give the same href %q\nTry: keep one entry for this address", previous, path, item.href)
		}
		hrefs[item.href] = path
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].order != items[j].order {
			return items[i].order < items[j].order
		}
		return items[i].href < items[j].href
	})
	data := navSource(items)
	if _, ok := plan.Get(navPath); ok {
		return vfs.Plan{}, fmt.Errorf("rebuild navigation: %s is already planned\nTry: report this generator bug", navPath)
	}
	if err := plan.Add(vfs.File{Path: navPath, Data: data, Class: string(manifest.Managed)}); err != nil {
		return vfs.Plan{}, err
	}
	return plan.Sorted(), nil
}

// isResourceRoute reports whether the files of a route folder mark a resource.
// A resource has +page.svelte and form.ts. Authentication pages have schema.ts,
// so schema.ts alone does not identify a resource (ADR 0039 §10.10). A former
// Node resource has +page.svelte, schema.ts, and fields.svelte and no form.ts,
// and it stays a resource after the upgrade (ADR 0041). No authentication page
// has fields.svelte.
func isResourceRoute(names map[string]bool) bool {
	return names["+page.svelte"] && (names["form.ts"] || names["schema.ts"] && names["fields.svelte"])
}

type navItem struct {
	href  string
	label string
	order int
}

type navMarker struct {
	label string
	order int
	line  int
}

var (
	navStart = regexp.MustCompile(`^<!--\s*spinup:nav(?:\s|-->)`)
	navPart  = regexp.MustCompile(`^(?:label\s*=\s*"([^"]*)"|order\s*=\s*([0-9]+))(?:\s+|$)`)
)

// parseNavMarker reads standalone marker lines and reports their source location.
func parseNavMarker(path string, data []byte) (*navMarker, error) {
	var marker *navMarker
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !navStart.MatchString(line) {
			continue
		}
		end := strings.Index(line, "-->")
		if end >= 0 && end != len(line)-3 {
			continue
		}
		fail := func(reason string) (*navMarker, error) {
			return nil, fmt.Errorf("read navigation marker: %s:%d: %s\nTry: use one <!-- spinup:nav label=\"Call log\" order=20 --> line with a valid label and order", path, i+1, reason)
		}
		if end < 0 {
			return fail("the marker has no closing -->")
		}
		if marker != nil {
			return fail("the page has more than one marker")
		}
		marker = &navMarker{order: 100, line: i + 1}
		body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line[:end], "<!--")), "spinup:nav"))
		seen := make(map[string]bool)
		for body != "" {
			part := navPart.FindStringSubmatch(body)
			if part == nil {
				return fail("the marker has an unknown key or an invalid value")
			}
			key := "order"
			if strings.HasPrefix(body, "label") {
				key = "label"
			}
			if seen[key] {
				return fail("the marker repeats " + key)
			}
			seen[key] = true
			if key == "label" {
				if utf8.RuneCountInString(part[1]) < 1 || utf8.RuneCountInString(part[1]) > 40 || strings.ContainsAny(part[1], "'\\<>\r\n") {
					return fail("the label must have 1 to 40 characters and no quotes, backslashes, angle brackets, or line breaks")
				}
				marker.label = part[1]
			} else {
				order, err := strconv.Atoi(part[2])
				if err != nil || order > 9999 {
					return fail("the order must be an integer from 0 to 9999")
				}
				marker.order = order
			}
			body = body[len(part[0]):]
		}
	}
	return marker, nil
}

func markedNavRoute(route string) (string, string, error) {
	var parts []string
	for _, part := range strings.Split(route, "/") {
		if strings.Contains(part, "[") {
			return "", "", fmt.Errorf("the route has a parameter and no fixed address")
		}
		if strings.HasPrefix(part, "(") && strings.HasSuffix(part, ")") {
			continue
		}
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "", "", fmt.Errorf("the root page redirects to home")
	}
	if parts[0] == "admin" {
		return "", "", fmt.Errorf("the route is under /admin and requires an operator")
	}
	label := strings.ReplaceAll(parts[len(parts)-1], "-", " ")
	runes := []rune(label)
	runes[0] = unicode.ToUpper(runes[0])
	return "/" + strings.Join(parts, "/"), string(runes), nil
}

type navRoute struct {
	names map[string]bool
	page  []byte
}

func navRouteFiles(root string, plan vfs.Plan, removed []string) (map[string]*navRoute, error) {
	removedSet := make(map[string]bool, len(removed))
	for _, path := range removed {
		removedSet[path] = true
	}
	planned := make(map[string]vfs.File, len(plan.Files))
	for _, file := range plan.Files {
		planned[file.Path] = file
		if file.Delete {
			removedSet[file.Path] = true
		}
	}
	routes := make(map[string]*navRoute)
	add := func(path string, data []byte) {
		route, name, ok := navRoutePath(path)
		if !ok {
			return
		}
		if routes[route] == nil {
			routes[route] = &navRoute{names: make(map[string]bool)}
		}
		routes[route].names[name] = true
		if name == "+page.svelte" {
			routes[route].page = data
		}
	}
	routesDir := filepath.Join(root, "web", "src", "routes")
	err := filepath.WalkDir(routesDir, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) && path == routesDir {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if _, ok := planned[rel]; ok || removedSet[rel] {
			return nil
		}
		_, name, ok := navRoutePath(rel)
		if !ok {
			return nil
		}
		var data []byte
		if name == "+page.svelte" {
			data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		add(rel, data)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read web routes: %w\nTry: check the web route directory and file permissions", err)
	}
	for _, file := range plan.Files {
		if !file.Delete && !removedSet[file.Path] {
			add(file.Path, file.Data)
		}
	}
	return routes, nil
}

func navRoutePath(path string) (string, string, bool) {
	const prefix = "web/src/routes/"
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(path, prefix)
	route, name := "", rest
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		route, name = rest[:i], rest[i+1:]
	}
	switch name {
	case "+page.svelte", "schema.ts", "form.ts", "fields.svelte":
		return route, name, true
	default:
		return "", "", false
	}
}

func navLabel(route string) string {
	words := strings.Fields(strings.ReplaceAll(route, "-", " "))
	for i, word := range words {
		runes := []rune(word)
		if len(runes) > 0 {
			runes[0] = unicode.ToUpper(runes[0])
			words[i] = string(runes)
		}
	}
	return strings.Join(words, " ")
}

func navSource(items []navItem) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by spinup. DO NOT EDIT.\n")
	b.WriteString("export type NavItem = { href: string; label: string };\n")
	b.WriteString("export const nav: NavItem[] = [\n")
	for _, item := range items {
		fmt.Fprintf(&b, "\t{ href: '%s', label: '%s' },\n", navString(item.href), navString(item.label))
	}
	b.WriteString("];\n")
	home := "/"
	if len(items) > 0 {
		home = items[0].href
	}
	fmt.Fprintf(&b, "export const home: string = '%s';\n", navString(home))
	return []byte(b.String())
}

func navString(value string) string {
	return strings.NewReplacer("\\", "\\\\", "'", "\\'", "\r", "\\r", "\n", "\\n").Replace(value)
}
