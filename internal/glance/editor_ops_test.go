package glance

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const editorOpsFixture = `# top comment
server:
  port: 8080 # the port

pages:
  - name: Home
    columns:
      - size: small
        widgets:
          # describes the clock
          - type: clock # inline
            hour-format: 24h
            timezones:
              - timezone: Europe/Paris
                label: Paris # city

          - type: rss
            title: "News"
            feeds:
              - url: https://example.com/feed
            # trailing comment about the next widget
          - $include: widgets.yml
      - size: full
        widgets:
          - type: group
            widgets:
              - type: html
                source: |
                  <p>hi</p>
                  <p>there</p>

  - name: Other
    columns:
      - size: full
        widgets: []
`

func mustOps(t *testing.T, raw string) []editorOp {
	t.Helper()
	var ops []editorOp
	if err := json.Unmarshal([]byte(raw), &ops); err != nil {
		t.Fatal(err)
	}
	return ops
}

func mustApply(t *testing.T, contents, ops string) string {
	t.Helper()
	out, err := applyEditorOps(contents, mustOps(t, ops))
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	return out
}

func expectOnlyChange(t *testing.T, got, old, new string) {
	t.Helper()
	if !strings.Contains(editorOpsFixture, old) {
		t.Fatalf("fixture doesn't contain %q", old)
	}
	want := strings.Replace(editorOpsFixture, old, new, 1)
	if got != want {
		t.Fatalf("unexpected output:\n%s\n--- want:\n%s", got, want)
	}
}

func TestEditorModel(t *testing.T) {
	model, err := buildEditorModel(editorOpsFixture)
	if err != nil {
		t.Fatal(err)
	}

	if model.Kind != "config" || len(model.Pages) != 2 {
		t.Fatalf("unexpected model: %+v", model)
	}

	home := model.Pages[0]
	if home.Values["name"] != "Home" || len(home.Columns) != 2 || home.Columns[0].Size != "small" {
		t.Fatalf("unexpected page: %+v", home)
	}

	widgets := home.Columns[0].Widgets
	if len(widgets) != 3 || widgets[0].Type != "clock" || widgets[1].Values["title"] != "News" || widgets[2].Include != "widgets.yml" {
		t.Fatalf("unexpected widgets: %+v", widgets)
	}

	group := home.Columns[1].Widgets[0]
	if group.Type != "group" || len(group.Children) != 1 || group.Children[0].Type != "html" {
		t.Fatalf("unexpected group: %+v", group)
	}
	if _, ok := group.Values["widgets"]; ok {
		t.Error("nested widgets should not be in the group's values")
	}

	if model.Sections["server"].Values["port"] != 8080 || model.Sections["theme"] == nil {
		t.Errorf("unexpected sections: %+v", model.Sections)
	}

	if m, _ := buildEditorModel("- type: clock\n- $include: x.yml\n"); m.Kind != "widgets" || len(m.Widgets) != 2 {
		t.Errorf("widgets file: %+v", m)
	}
}

func TestEditorSetScalarKeepsLineComment(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["server"], "changes": [{"key": "port", "value": 9090}]}]`)
	expectOnlyChange(t, out, "  port: 8080 # the port\n", "  port: 9090 # the port\n")
}

func TestEditorSetKeepsQuoting(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["pages", 0, "columns", 0, "widgets", 1], "changes": [{"key": "title", "value": "Headlines"}]}]`)
	expectOnlyChange(t, out, `title: "News"`, `title: "Headlines"`)
}

func TestEditorSetNewKeys(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[
		{"op": "set", "path": ["pages", 0, "columns", 0, "widgets", 1], "changes": [{"key": "limit", "value": 5}]},
		{"op": "set", "path": ["server"], "changes": [{"key": "host", "value": "0.0.0.0"}]}
	]`)

	want := strings.Replace(editorOpsFixture, "              - url: https://example.com/feed\n", "              - url: https://example.com/feed\n            limit: 5\n", 1)
	want = strings.Replace(want, "  port: 8080 # the port\n", "  port: 8080 # the port\n  host: 0.0.0.0\n", 1)
	if out != want {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestEditorSetTitleGoesBelowType(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["pages", 0, "columns", 0, "widgets", 0], "changes": [{"key": "title", "value": "Time"}]}]`)
	expectOnlyChange(t, out, "          - type: clock # inline\n", "          - type: clock # inline\n            title: Time\n")
}

func TestEditorSetCreatesMissingSection(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["branding"], "changes": [{"key": "logo-text", "value": "G"}]}]`)
	expectOnlyChange(t, out, "\npages:\n", "\nbranding:\n  logo-text: G\n\npages:\n")
}

func TestEditorDeleteKeys(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["pages", 0, "columns", 0, "widgets", 0], "changes": [{"key": "timezones", "value": null}]}]`)
	expectOnlyChange(t, out, "            hour-format: 24h\n            timezones:\n              - timezone: Europe/Paris\n                label: Paris # city\n", "            hour-format: 24h\n")

	// the first key of an item shares the dash line
	out = mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["pages", 0, "columns", 1], "changes": [{"key": "size", "value": null}]}]`)
	expectOnlyChange(t, out, "      - size: full\n        widgets:\n          - type: group", "      - widgets:\n          - type: group")
}

func TestEditorSetNestedKeepsComments(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "set", "path": ["pages", 0, "columns", 0, "widgets", 0], "changes": [
		{"key": "timezones", "value": [{"timezone": "Europe/Paris", "label": "Paris!"}, {"timezone": "Asia/Tokyo", "label": "Tokyo"}]}
	]}]`)
	expectOnlyChange(t, out, "                label: Paris # city\n", "                label: Paris! # city\n              - timezone: Asia/Tokyo\n                label: Tokyo\n")
}

func TestEditorRemoveItem(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "remove", "path": ["pages", 0, "columns", 0, "widgets", 0]}]`)
	expectOnlyChange(t, out, "          # describes the clock\n          - type: clock # inline\n            hour-format: 24h\n            timezones:\n              - timezone: Europe/Paris\n                label: Paris # city\n\n", "")
}

func TestEditorInsertItem(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "insert", "path": ["pages", 0, "columns", 0, "widgets"], "index": 1, "value": {"type": "search", "title": "Find"}}]`)
	expectOnlyChange(t, out, "\n          - type: rss\n", "\n          - type: search\n            title: Find\n\n          - type: rss\n")

	// into an empty list
	out = mustApply(t, editorOpsFixture, `[{"op": "insert", "path": ["pages", 1, "columns", 0, "widgets"], "value": {"type": "clock"}}]`)
	expectOnlyChange(t, out, "        widgets: []\n", "        widgets:\n          - type: clock\n")

	// a new page
	out = mustApply(t, editorOpsFixture, `[{"op": "insert", "path": ["pages"], "value": {"name": "New", "columns": [{"size": "full", "widgets": []}]}}]`)
	if !strings.HasSuffix(out, "        widgets: []\n\n  - name: New\n    columns:\n      - size: full\n        widgets: []\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestEditorMoveItem(t *testing.T) {
	// down within the same list, the index is after removal
	out := mustApply(t, editorOpsFixture, `[{"op": "move", "path": ["pages", 0, "columns", 0, "widgets", 0], "to": ["pages", 0, "columns", 0, "widgets"], "index": 1}]`)
	if !strings.Contains(out, "        widgets:\n          - type: rss\n            title: \"News\"\n            feeds:\n              - url: https://example.com/feed\n          # describes the clock\n          - type: clock # inline\n            hour-format: 24h\n            timezones:\n              - timezone: Europe/Paris\n                label: Paris # city\n            # trailing comment about the next widget\n          - $include: widgets.yml\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}

	// into a nested list with a different indentation
	out = mustApply(t, editorOpsFixture, `[{"op": "move", "path": ["pages", 0, "columns", 0, "widgets", 1], "to": ["pages", 0, "columns", 1, "widgets", 0, "widgets"], "index": 0}]`)
	if !strings.Contains(out, "            widgets:\n              - type: rss\n                title: \"News\"\n                feeds:\n                  - url: https://example.com/feed\n              - type: html\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}

	// into an empty list on another page
	out = mustApply(t, editorOpsFixture, `[{"op": "move", "path": ["pages", 0, "columns", 0, "widgets", 2], "to": ["pages", 1, "columns", 0, "widgets"]}]`)
	if !strings.HasSuffix(out, "        widgets:\n          - $include: widgets.yml\n") || strings.Count(out, "$include") != 1 {
		t.Fatalf("unexpected output:\n%s", out)
	}

	if _, err := applyEditorOps(editorOpsFixture, mustOps(t, `[{"op": "move", "path": ["pages", 0, "columns", 1, "widgets", 0], "to": ["pages", 0, "columns", 1, "widgets", 0, "widgets"]}]`)); err == nil {
		t.Error("moving an item into itself should fail")
	}
}

func TestEditorDuplicateItem(t *testing.T) {
	out := mustApply(t, editorOpsFixture, `[{"op": "duplicate", "path": ["pages", 1]}, {"op": "set", "path": ["pages", 2], "changes": [{"key": "name", "value": "Other copy"}]}]`)
	if !strings.HasSuffix(out, "  - name: Other\n    columns:\n      - size: full\n        widgets: []\n\n  - name: Other copy\n    columns:\n      - size: full\n        widgets: []\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestEditorOpErrors(t *testing.T) {
	for _, ops := range []string{
		`[{"op": "nope"}]`,
		`[{"op": "remove", "path": ["pages", 9]}]`,
		`[{"op": "set", "path": ["pages"], "changes": [{"key": "x", "value": 1}]}]`,
		`[{"op": "set", "path": ["server"], "changes": [{"key": "port", "value": {"$yaml": "[unclosed"}}]}]`,
		`[{"op": "remove", "path": ["pages", 1, "columns", 0, "widgets", 0]}]`,
	} {
		if _, err := applyEditorOps(editorOpsFixture, mustOps(t, ops)); err == nil {
			t.Errorf("expected an error for %s", ops)
		}
	}
}

// Rewriting every widget and page of the upstream example config with its
// own values must not change a single byte
func TestEditorNoopSetIsLossless(t *testing.T) {
	raw, err := os.ReadFile("../../docs/glance.yml")
	if err != nil {
		t.Skip(err)
	}
	contents := string(raw)

	model, err := buildEditorModel(contents)
	if err != nil {
		t.Fatal(err)
	}

	var targets []*editorValues
	var collect func(widgets []*editorWidget)
	collect = func(widgets []*editorWidget) {
		for _, w := range widgets {
			if w.Include == "" {
				targets = append(targets, &w.editorValues)
			}
			collect(w.Children)
		}
	}
	for _, page := range model.Pages {
		targets = append(targets, &page.editorValues)
		for _, column := range page.Columns {
			collect(column.Widgets)
		}
	}

	if len(targets) < 10 {
		t.Fatalf("expected many targets, got %d", len(targets))
	}

	for _, target := range targets {
		changes := []editorKeyChange{}
		for _, key := range target.Keys {
			if key == "type" || key == "columns" || key == "widgets" {
				continue
			}
			value, _ := json.Marshal(target.Values[key])
			changes = append(changes, editorKeyChange{Key: key, Value: orderedJSON{raw: value}})
		}

		out, err := applyEditorOps(contents, []editorOp{{Op: "set", Path: target.Path, Changes: changes}})
		if err != nil {
			t.Errorf("%v: %v", target.Path, err)
			continue
		}
		if out != contents {
			t.Errorf("%v: no-op set changed the file", target.Path)
		}
	}
}
