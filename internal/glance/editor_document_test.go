package glance

import (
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
