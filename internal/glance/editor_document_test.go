package glance

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const editorDocFixture = `# top comment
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
`

func mustChanges(t *testing.T, raw string) []editorKeyChange {
	t.Helper()
	var changes []editorKeyChange
	if err := json.Unmarshal([]byte(raw), &changes); err != nil {
		t.Fatal(err)
	}
	return changes
}

func TestEditorOutline(t *testing.T) {
	entries, err := buildEditorOutline(editorDocFixture)
	if err != nil {
		t.Fatal(err)
	}

	got := []string{}
	for _, e := range entries {
		label := e.Type
		if e.Include != "" {
			label = "include:" + e.Include
		}
		got = append(got, label+"@"+strings.Join(e.Context, "/"))
	}

	want := []string{
		"clock@Home/Column 1",
		"rss@Home/Column 1",
		"include:widgets.yml@Home/Column 1",
		"group@Home/Column 2",
		"html@Home/Column 2/group",
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("outline mismatch\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if entries[1].Values["title"] != "News" || !strings.Contains(entries[1].YAML["feeds"], "https://example.com/feed") {
		t.Errorf("unexpected rss values: %+v", entries[1])
	}
}

func TestEditorWidgetEditKeepsRestOfFile(t *testing.T) {
	entries, _ := buildEditorOutline(editorDocFixture)
	rss := entries[1]

	out, err := applyEditorWidgetEdit(editorDocFixture, rss.Path, mustChanges(t, `[
		{"key": "title", "value": "Headlines"},
		{"key": "limit", "value": 5},
		{"key": "collapse-after", "value": null}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	want := strings.Replace(editorDocFixture,
		"          - type: rss\n            title: \"News\"\n            feeds:\n              - url: https://example.com/feed\n",
		"          - type: rss\n            title: \"Headlines\"\n            feeds:\n              - url: https://example.com/feed\n            limit: 5\n", 1)

	if out != want {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestEditorWidgetEditKeepsCommentsInWidget(t *testing.T) {
	entries, _ := buildEditorOutline(editorDocFixture)
	clock := entries[0]

	out, err := applyEditorWidgetEdit(editorDocFixture, clock.Path, mustChanges(t, `[
		{"key": "hour-format", "value": "12h"},
		{"key": "timezones", "value": [{"timezone": "Europe/Paris", "label": "Paris!"}, {"timezone": "Asia/Tokyo", "label": "Tokyo"}]}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []string{
		"# top comment",
		"          # describes the clock\n          - type: clock # inline\n            hour-format: 12h\n",
		"label: Paris! # city",
		"- timezone: Asia/Tokyo\n                label: Tokyo\n\n          - type: rss",
		"            # trailing comment about the next widget\n          - $include: widgets.yml",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("expected output to contain %q, got:\n%s", s, out)
		}
	}

	if strings.Count(out, "# describes the clock") != 1 || strings.Count(out, "# inline") != 1 {
		t.Errorf("comments duplicated:\n%s", out)
	}
}

func TestEditorWidgetEditNestedAndBlockScalars(t *testing.T) {
	entries, _ := buildEditorOutline(editorDocFixture)
	html := entries[4]

	out, err := applyEditorWidgetEdit(editorDocFixture, html.Path, mustChanges(t, `[
		{"key": "source", "value": "<p>one</p>\n<p>two</p>\n"}
	]`))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "              - type: html\n                source: |\n                  <p>one</p>\n                  <p>two</p>\n") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestEditorWidgetEditYAMLValueAndErrors(t *testing.T) {
	entries, _ := buildEditorOutline(editorDocFixture)
	rss := entries[1]

	out, err := applyEditorWidgetEdit(editorDocFixture, rss.Path, mustChanges(t, `[
		{"key": "feeds", "value": {"$yaml": "- url: https://a.example\n  title: A\n- url: https://b.example\n"}}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "              - url: https://a.example\n                title: A\n              - url: https://b.example\n") {
		t.Errorf("unexpected output:\n%s", out)
	}

	if _, err := applyEditorWidgetEdit(editorDocFixture, rss.Path, mustChanges(t, `[{"key": "type", "value": "clock"}]`)); err == nil {
		t.Error("changing type should fail")
	}

	if _, err := applyEditorWidgetEdit(editorDocFixture, []any{"pages"}, nil); err == nil {
		t.Error("non-widget path should fail")
	}

	if _, err := applyEditorWidgetEdit(editorDocFixture, rss.Path, mustChanges(t, `[{"key": "feeds", "value": {"$yaml": "[unclosed"}}]`)); err == nil {
		t.Error("invalid yaml should fail")
	}
}

// Every widget in the upstream example config can be rewritten with no changes
// without touching a single byte of the file
func TestEditorWidgetNoopEditIsLossless(t *testing.T) {
	contents, err := os.ReadFile("../../docs/glance.yml")
	if err != nil {
		t.Skip(err)
	}

	entries, err := buildEditorOutline(string(contents))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 5 {
		t.Fatalf("expected widgets in example config, got %d", len(entries))
	}

	for _, e := range entries {
		if e.Include != "" {
			continue
		}

		changes := []editorKeyChange{}
		for _, key := range e.Keys {
			if key == "type" {
				continue
			}
			raw, _ := json.Marshal(e.Values[key])
			changes = append(changes, editorKeyChange{Key: key, Value: orderedJSON{raw: raw}})
		}

		out, err := applyEditorWidgetEdit(string(contents), e.Path, changes)
		if err != nil {
			t.Errorf("%s at line %d: %v", e.Type, e.Line, err)
			continue
		}

		if out != string(contents) {
			t.Errorf("%s at line %d: no-op edit changed the file", e.Type, e.Line)
		}
	}
}

func TestEditorSchema(t *testing.T) {
	for _, widgetType := range editorWidgetTypes {
		if _, err := newWidget(widgetType); err != nil {
			t.Errorf("schema lists unknown widget type %s", widgetType)
		}
	}

	schemas := buildEditorSchema()
	byType := map[string]editorWidgetSchema{}
	for _, s := range schemas {
		byType[s.Type] = s
	}

	find := func(widgetType, key string) editorField {
		for _, f := range byType[widgetType].Fields {
			if f.Key == key {
				return f
			}
		}
		t.Fatalf("%s has no field %s", widgetType, key)
		return editorField{}
	}

	if f := find("search", "search-engine"); f.Kind != editorFieldString || !strings.Contains(strings.Join(f.Options, ","), "brave") {
		t.Errorf("search-engine: %+v", f)
	}
	if f := find("clock", "title"); f.Kind != editorFieldString {
		t.Errorf("inline base fields should be included: %+v", f)
	}
	if f := find("clock", "timezones"); f.Kind != editorFieldList || len(f.Fields) != 2 {
		t.Errorf("timezones: %+v", f)
	}
	if f := find("group", "widgets"); f.Kind != editorFieldWidgets {
		t.Errorf("group widgets: %+v", f)
	}
	if f := find("rss", "cache"); f.Kind != editorFieldDuration {
		t.Errorf("cache: %+v", f)
	}
	if f := find("html", "source"); f.Kind != editorFieldText {
		t.Errorf("html source: %+v", f)
	}
	for _, f := range byType["clock"].Fields {
		if f.Key == "type" {
			t.Error("type should not be an editable field")
		}
	}
}
