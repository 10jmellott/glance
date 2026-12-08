package glance

import (
	"slices"
	"strings"
	"testing"
)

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

// The hand-kept option, text and open-option tables must only name fields
// that exist, so a renamed or removed field in Glance fails here
func TestEditorSchemaTablesMatchFields(t *testing.T) {
	schema := editorFullSchemaOnce()
	known := map[string]bool{}
	var walk func(prefix string, fields []editorField)
	walk = func(prefix string, fields []editorField) {
		for _, f := range fields {
			known[prefix+"."+f.Key] = true
			walk(prefix+"."+f.Key, f.Fields)
		}
	}
	for _, w := range schema.Widgets {
		walk(w.Type, w.Fields)
	}
	walk("page", schema.Page)

	matches := func(path string) bool {
		if rest, ok := strings.CutPrefix(path, "*."); ok {
			for k := range known {
				if strings.HasSuffix(k, "."+rest) {
					return true
				}
			}
			return false
		}
		return known[path]
	}

	for path := range editorFieldOptions {
		if !matches(path) {
			t.Errorf("editorFieldOptions names %s, which isn't a field", path)
		}
	}
	for _, path := range append(append([]string{}, editorTextFields...), editorOpenOptionFields...) {
		if !matches(path) {
			t.Errorf("%s isn't a field", path)
		}
	}
}

func TestEditorWidgetTypesFromRegistry(t *testing.T) {
	if len(editorWidgetTypes) != len(widgetConstructors) {
		t.Fatalf("editor lists %d widget types, registry has %d", len(editorWidgetTypes), len(widgetConstructors))
	}
	for alias := range widgetTypeAliases {
		if slices.Contains(editorWidgetTypes, alias) {
			t.Errorf("alias %s shouldn't be offered", alias)
		}
		if _, err := newWidget(alias); err != nil {
			t.Errorf("alias %s: %v", alias, err)
		}
	}

	schema := editorFullSchemaOnce()
	for _, key := range []string{"server", "auth", "editor", "theme", "branding", "document"} {
		if !slices.Contains(schema.SectionOrder, key) {
			t.Errorf("section %s missing", key)
		}
	}
	for _, f := range schema.Sections["auth"] {
		if f.Key == "users" && (f.Kind != editorFieldMap || len(f.Fields) != 3) {
			t.Errorf("auth.users: %+v", f)
		}
	}
	for _, w := range schema.Widgets {
		for _, f := range w.Fields {
			if f.Shared != slices.Contains([]string{"title", "title-url", "hide-header", "css-class", "cache"}, f.Key) {
				t.Errorf("%s.%s shared=%v", w.Type, f.Key, f.Shared)
			}
		}
	}
}
