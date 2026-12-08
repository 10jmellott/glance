package glance

import (
	"html/template"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Every widget type the editor offers, read from the same registry newWidget uses
var editorWidgetTypes = sortedMapKeys(widgetConstructors)

// Top-level config sections the editor has forms for: every mapping in the
// config struct, in the order it declares them
var editorSectionKeys = func() []string {
	keys := []string{}
	configType := reflect.TypeFor[config]()
	for i := range configType.NumField() {
		field := configType.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name != "" && name != "-" && derefType(field.Type).Kind() == reflect.Struct {
			keys = append(keys, name)
		}
	}
	return keys
}()

// Field kinds understood by the editor's form renderer
const (
	editorFieldString   = "string"
	editorFieldText     = "text" // multi-line string
	editorFieldBool     = "bool"
	editorFieldNumber   = "number"
	editorFieldDuration = "duration"
	editorFieldColor    = "color"
	editorFieldStrings  = "strings" // list of strings
	editorFieldList     = "list"    // list of objects described by Fields
	editorFieldObject   = "object"  // object described by Fields
	editorFieldMap      = "map"     // map of names to objects described by Fields
	editorFieldWidgets  = "widgets" // nested widgets, edited separately
	editorFieldYAML     = "yaml"    // anything else, edited as a YAML snippet
)

type editorField struct {
	Key     string        `json:"key"`
	Kind    string        `json:"kind"`
	Fields  []editorField `json:"fields,omitempty"`
	Options []string      `json:"options,omitempty"`
	// Options are suggestions and any other value is accepted too
	OpenOptions bool `json:"openOptions,omitempty"`
	// Declared on widgetBase, so every widget has it
	Shared bool `json:"shared,omitempty"`
}

type editorWidgetSchema struct {
	Type   string        `json:"type"`
	Fields []editorField `json:"fields"`
}

// Hand-kept details that can't be read from the struct definitions. Options are
// suggestions, the form still accepts any value since many fields also take
// custom ones (e.g. a search engine URL).
var editorFieldOptions = map[string][]string{
	"*.hour-format":                 {"12h", "24h"},
	"weather.units":                 {"metric", "imperial"},
	"search.search-engine":          sortedMapKeys(searchEngines),
	"search.target":                 {"_blank", "_self", "_parent", "_top"},
	"bookmarks.groups.target":       {"_blank", "_self", "_parent", "_top"},
	"videos.style":                  {"horizontal-cards", "grid-cards", "vertical-list"},
	"rss.style":                     {"vertical-list", "detailed-list", "horizontal-cards", "horizontal-cards-2"},
	"reddit.style":                  {"vertical-list", "horizontal-cards", "vertical-cards"},
	"reddit.sort-by":                {"hot", "new", "top", "rising"},
	"reddit.top-period":             {"hour", "day", "week", "month", "year", "all"},
	"hacker-news.sort-by":           {"top", "new", "best"},
	"monitor.style":                 {"compact"},
	"markets.sort-by":               {"change", "absolute-change"},
	"twitch-channels.sort-by":       {"viewers", "live"},
	"dns-stats.service":             {"adguard", "pihole", "pihole-v6", "technitium"},
	"lobsters.sort-by":              {"hot", "new"},
	"calendar.first-day-of-week":    {"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"},
	"page.width":                    {"default", "wide", "slim"},
	"page.desktop-navigation-width": {"default", "wide", "slim"},
}

// Fields whose options are only suggestions, e.g. a search engine can also be a URL
var editorOpenOptionFields = []string{"search.search-engine", "search.target", "bookmarks.groups.target"}

var editorTextFields = []string{"*.template", "html.source", "custom-api.template"}

var (
	durationFieldType   = reflect.TypeFor[durationField]()
	timeDurationType    = reflect.TypeFor[time.Duration]()
	hslColorFieldType   = reflect.TypeFor[hslColorField]()
	templateHTMLType    = reflect.TypeFor[template.HTML]()
	widgetsType         = reflect.TypeFor[widgets]()
	widgetBaseType      = reflect.TypeFor[widgetBase]()
	yamlUnmarshalerType = reflect.TypeFor[yaml.Unmarshaler]()
)

var editorSchemaOnce = sync.OnceValue(buildEditorSchema)

type editorSchema struct {
	Widgets      []editorWidgetSchema     `json:"widgets"`
	Page         []editorField            `json:"page"`
	Sections     map[string][]editorField `json:"sections"`
	SectionOrder []string                 `json:"sectionOrder"`
}

var editorFullSchemaOnce = sync.OnceValue(func() editorSchema {
	schema := editorSchema{
		Widgets:      editorSchemaOnce(),
		Sections:     map[string][]editorField{},
		SectionOrder: editorSectionKeys,
	}

	for _, field := range editorFieldsOf(reflect.TypeFor[page](), "page", "") {
		if field.Key != "columns" && field.Key != "head-widgets" {
			schema.Page = append(schema.Page, field)
		}
	}

	configType := reflect.TypeFor[config]()
	for i := range configType.NumField() {
		field := configType.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if !slices.Contains(editorSectionKeys, name) {
			continue
		}
		schema.Sections[name] = editorFieldsOf(field.Type, name, "")
	}

	return schema
})

func buildEditorSchema() []editorWidgetSchema {
	schemas := make([]editorWidgetSchema, 0, len(editorWidgetTypes))

	for _, widgetType := range editorWidgetTypes {
		w, err := newWidget(widgetType)
		if err != nil {
			continue
		}

		schemas = append(schemas, editorWidgetSchema{
			Type:   widgetType,
			Fields: editorFieldsOf(reflect.TypeOf(w).Elem(), widgetType, ""),
		})
	}

	return schemas
}

func editorFieldsOf(t reflect.Type, widgetType, prefix string) []editorField {
	fields := make([]editorField, 0, t.NumField())

	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("yaml")

		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}

		if strings.Contains(opts, "inline") {
			inlined := editorFieldsOf(derefType(sf.Type), widgetType, prefix)
			if derefType(sf.Type) == widgetBaseType {
				for i := range inlined {
					inlined[i].Shared = true
				}
			}
			fields = append(fields, inlined...)
			continue
		}

		// untagged and unexported fields are internal state, leave them to the YAML view
		if name == "" || !sf.IsExported() {
			continue
		}

		// the type is fixed once a widget is created
		if prefix == "" && name == "type" {
			continue
		}

		path := name
		if prefix != "" {
			path = prefix + "." + name
		}

		fields = append(fields, editorFieldFor(sf.Type, name, widgetType, path))
	}

	return fields
}

func editorFieldFor(t reflect.Type, key, widgetType, path string) editorField {
	field := editorField{Key: key, Options: lookupEditorOptions(widgetType, path)}
	field.OpenOptions = len(field.Options) > 0 && lookupEditorPath(editorOpenOptionFields, widgetType, path)
	t = derefType(t)

	switch {
	case t == widgetsType:
		field.Kind = editorFieldWidgets
	case t == durationFieldType || t == timeDurationType:
		field.Kind = editorFieldDuration
	case t == hslColorFieldType:
		field.Kind = editorFieldColor
	case t == templateHTMLType:
		field.Kind = editorFieldText
	case implementsYAMLUnmarshaler(t):
		// custom parsing means the YAML shape doesn't match the Go type,
		// strings stay strings, everything else is edited as YAML
		if t.Kind() == reflect.String {
			field.Kind = editorFieldString
		} else {
			field.Kind = editorFieldYAML
		}
	case t.Kind() == reflect.String:
		field.Kind = editorFieldString
		if lookupEditorPath(editorTextFields, widgetType, path) {
			field.Kind = editorFieldText
		}
	case t.Kind() == reflect.Bool:
		field.Kind = editorFieldBool
	case isNumberKind(t.Kind()):
		field.Kind = editorFieldNumber
	case t.Kind() == reflect.Slice:
		elem := derefType(t.Elem())
		switch {
		case elem.Kind() == reflect.String && !implementsYAMLUnmarshaler(elem):
			field.Kind = editorFieldStrings
		case elem.Kind() == reflect.Struct && !implementsYAMLUnmarshaler(elem):
			field.Kind = editorFieldList
			field.Fields = editorFieldsOf(elem, widgetType, path)
		default:
			field.Kind = editorFieldYAML
		}
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String && derefType(t.Elem()).Kind() == reflect.Struct && !implementsYAMLUnmarshaler(derefType(t.Elem())):
		field.Kind = editorFieldMap
		field.Fields = editorFieldsOf(derefType(t.Elem()), widgetType, path)
	case t.Kind() == reflect.Struct:
		field.Kind = editorFieldObject
		field.Fields = editorFieldsOf(t, widgetType, path)
	default:
		field.Kind = editorFieldYAML
	}

	return field
}

func lookupEditorOptions(widgetType, path string) []string {
	if options, ok := editorFieldOptions[widgetType+"."+path]; ok {
		return options
	}
	return editorFieldOptions["*."+path]
}

func lookupEditorPath(paths []string, widgetType, path string) bool {
	return slices.Contains(paths, widgetType+"."+path) || slices.Contains(paths, "*."+path)
}

func implementsYAMLUnmarshaler(t reflect.Type) bool {
	return t.Implements(yamlUnmarshalerType) || reflect.PointerTo(t).Implements(yamlUnmarshalerType)
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func isNumberKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *application) handleEditorSchemaRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) {
		return
	}

	writeEditorJSON(w, http.StatusOK, editorFullSchemaOnce())
}
