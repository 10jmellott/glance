package glance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// What the editor UI renders: the pages, columns and widgets of a file along
// with the values of every mapping it can show a form for. Paths point into
// the file so that edits can be sent back as operations.

type editorModel struct {
	// config: a main config file. page: a file holding a single page.
	// widgets: a file holding a list of widgets. other: anything else.
	Kind     string                   `json:"kind"`
	Sections map[string]*editorValues `json:"sections,omitempty"`
	Pages    []*editorPage            `json:"pages,omitempty"`
	// for kind widgets
	Widgets     []*editorWidget `json:"widgets,omitempty"`
	WidgetsPath []any           `json:"widgetsPath,omitempty"`
}

type editorValues struct {
	Path   []any             `json:"path"`
	Keys   []string          `json:"keys"`
	Values map[string]any    `json:"values"`
	YAML   map[string]string `json:"yaml"`
}

type editorPage struct {
	editorValues
	Include         string          `json:"include,omitempty"`
	Columns         []*editorColumn `json:"columns"`
	ColumnsPath     []any           `json:"columnsPath"`
	HeadWidgets     []*editorWidget `json:"headWidgets,omitempty"`
	HeadWidgetsPath []any           `json:"headWidgetsPath"`
}

type editorColumn struct {
	Path        []any           `json:"path"`
	Size        string          `json:"size"`
	Widgets     []*editorWidget `json:"widgets"`
	WidgetsPath []any           `json:"widgetsPath"`
}

type editorWidget struct {
	editorValues
	Type    string `json:"type,omitempty"`
	Include string `json:"include,omitempty"`
	Line    int    `json:"line"`
	// nested widgets of group and split-column
	Children     []*editorWidget `json:"children,omitempty"`
	ChildrenPath []any           `json:"childrenPath,omitempty"`
}

var editorSectionKeys = []string{"server", "auth", "editor", "theme", "branding", "document"}

func buildEditorModel(contents string) (*editorModel, error) {
	root, err := parseEditorDocument(contents)
	if err != nil {
		return nil, err
	}

	model := &editorModel{Kind: "other"}

	switch {
	case root.Kind == yaml.MappingNode && hasKey(root, "pages"):
		model.Kind = "config"
		model.Sections = map[string]*editorValues{}
		for _, key := range editorSectionKeys {
			path := []any{key}
			_, value := findMappingKey(root, key)
			if value == nil || value.Kind == yaml.MappingNode || isNullNode(value) {
				model.Sections[key] = mappingValues(value, path)
			}
		}

		_, pages := findMappingKey(root, "pages")
		if pages.Kind == yaml.SequenceNode {
			for i, item := range pages.Content {
				model.Pages = append(model.Pages, buildEditorPage(item, []any{"pages", i}))
			}
		}
	case root.Kind == yaml.MappingNode && hasKey(root, "columns"):
		model.Kind = "page"
		model.Pages = []*editorPage{buildEditorPage(root, []any{})}
	case root.Kind == yaml.SequenceNode:
		model.Kind = "widgets"
		model.WidgetsPath = []any{}
		model.Widgets = buildEditorWidgets(root, []any{})
	}

	return model, nil
}

func buildEditorPage(node *yaml.Node, path []any) *editorPage {
	page := &editorPage{
		ColumnsPath:     appendPath(path, "columns"),
		HeadWidgetsPath: appendPath(path, "head-widgets"),
		Columns:         []*editorColumn{},
	}

	if include, ok := nodeInclude(node); ok {
		page.Path = path
		page.Include = include
		return page
	}

	page.editorValues = *mappingValues(node, path)

	if _, columns := findMappingKey(node, "columns"); columns != nil && columns.Kind == yaml.SequenceNode {
		for i, item := range columns.Content {
			columnPath := appendPath(path, "columns", i)
			column := &editorColumn{
				Path:        columnPath,
				Size:        mappingScalar(item, "size"),
				WidgetsPath: appendPath(columnPath, "widgets"),
				Widgets:     []*editorWidget{},
			}
			if _, widgets := findMappingKey(item, "widgets"); widgets != nil {
				column.Widgets = buildEditorWidgets(widgets, column.WidgetsPath)
			}
			page.Columns = append(page.Columns, column)
		}
	}

	if _, head := findMappingKey(node, "head-widgets"); head != nil {
		page.HeadWidgets = buildEditorWidgets(head, page.HeadWidgetsPath)
	}

	return page
}

func buildEditorWidgets(list *yaml.Node, path []any) []*editorWidget {
	widgets := []*editorWidget{}
	if list.Kind != yaml.SequenceNode {
		return widgets
	}

	for i, item := range list.Content {
		itemPath := appendPath(path, i)
		widget := &editorWidget{Line: item.Line}

		if include, ok := nodeInclude(item); ok {
			widget.Path = itemPath
			widget.Include = include
			widgets = append(widgets, widget)
			continue
		}

		if item.Kind != yaml.MappingNode {
			continue
		}

		widget.editorValues = *mappingValues(item, itemPath)
		widget.Type = mappingScalar(item, "type")

		if _, children := findMappingKey(item, "widgets"); children != nil || widget.Type == "group" || widget.Type == "split-column" {
			widget.ChildrenPath = appendPath(itemPath, "widgets")
			if children != nil {
				widget.Children = buildEditorWidgets(children, widget.ChildrenPath)
			}
			delete(widget.Values, "widgets")
			delete(widget.YAML, "widgets")
		}

		widgets = append(widgets, widget)
	}

	return widgets
}

func mappingValues(node *yaml.Node, path []any) *editorValues {
	values := &editorValues{
		Path:   path,
		Keys:   []string{},
		Values: map[string]any{},
		YAML:   map[string]string{},
	}

	if node == nil || node.Kind != yaml.MappingNode {
		return values
	}

	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		values.Keys = append(values.Keys, key)

		var decoded any
		if err := value.Decode(&decoded); err == nil {
			values.Values[key] = jsonSafe(decoded)
		}

		if value.Kind != yaml.ScalarNode {
			if text, err := encodeYAMLNode(value, 2); err == nil {
				values.YAML[key] = text
			}
		}
	}

	return values
}

func nodeInclude(node *yaml.Node) (string, bool) {
	if node.Kind == yaml.MappingNode {
		return mappingIncludeValue(node)
	}
	if node.Kind == yaml.ScalarNode && strings.HasPrefix(node.Tag, "!include") {
		return node.Value, true
	}
	return "", false
}

func hasKey(node *yaml.Node, key string) bool {
	k, _ := findMappingKey(node, key)
	return k != nil
}

func appendPath(path []any, segments ...any) []any {
	return append(clonePath(path), segments...)
}

func (a *application) handleEditorModelRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, editorMaxRequestBytes)
	var req editorDocumentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeEditorError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "")
		return
	}

	model, err := buildEditorModel(req.Contents)
	if err != nil {
		writeEditorError(w, http.StatusUnprocessableEntity, err.Error(), "")
		return
	}

	writeEditorJSON(w, http.StatusOK, struct {
		Model *editorModel `json:"model"`
	}{model})
}

//
// Variables referenced by the config
//

type editorVariable struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Set  bool   `json:"set"`
}

// Lists the ${...} variables used across the config files and whether each
// one resolves. Values are never returned.
func (a *application) handleEditorVariablesRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) {
		return
	}

	files, err := readEditorFiles(a.configPath)
	if err != nil {
		writeEditorError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}

	seen := map[string]*editorVariable{}
	for _, file := range files {
		for _, match := range configVariablePattern.FindAllStringSubmatch(file.Contents, -1) {
			if match[1] == "\\" {
				continue
			}
			varType, name := match[2], match[3]
			if varType == "" {
				varType = configVarTypeEnv
			}
			key := varType + ":" + name
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = &editorVariable{Name: name, Type: varType, Set: editorVariableIsSet(varType, name)}
		}
	}

	variables := make([]*editorVariable, 0, len(seen))
	for _, v := range seen {
		variables = append(variables, v)
	}
	sort.Slice(variables, func(i, j int) bool { return variables[i].Name < variables[j].Name })

	writeEditorJSON(w, http.StatusOK, struct {
		Variables []*editorVariable `json:"variables"`
	}{variables})
}

func editorVariableIsSet(varType, name string) bool {
	switch varType {
	case configVarTypeEnv:
		_, ok := os.LookupEnv(name)
		return ok
	case configVarTypeSecret:
		_, err := os.Stat(filepath.Join("/run/secrets", name))
		return err == nil
	case configVarTypeFileFromEnv:
		path, ok := os.LookupEnv(name)
		if !ok {
			return false
		}
		_, err := os.Stat(path)
		return err == nil
	}
	return false
}
