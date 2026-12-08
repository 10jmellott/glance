package glance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"
)

// The form view edits one widget at a time. Instead of re-serializing the whole
// file, which would drop blank lines and reformat everything, the edited widget
// is re-encoded on its own and spliced back into the original text, so the rest
// of the file stays byte for byte the same.

type editorOutlineEntry struct {
	Path    []any          `json:"path"`
	Type    string         `json:"type,omitempty"`
	Include string         `json:"include,omitempty"`
	Context []string       `json:"context"`
	Line    int            `json:"line"`
	Keys    []string       `json:"keys,omitempty"`
	Values  map[string]any `json:"values,omitempty"`
	// YAML text of every non-scalar value, for fields edited as YAML
	YAML map[string]string `json:"yaml,omitempty"`
}

type editorDocumentRequest struct {
	Contents string `json:"contents"`
}

type editorWidgetEditRequest struct {
	Contents string            `json:"contents"`
	Path     []any             `json:"path"`
	Changes  []editorKeyChange `json:"changes"`
}

type editorKeyChange struct {
	Key string `json:"key"`
	// Absent or null removes the key. An object of the form {"$yaml": "..."}
	// sets the value from YAML text. Objects keep their key order.
	Value orderedJSON `json:"value"`
}

func parseEditorDocument(contents string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(contents), &doc); err != nil {
		return nil, err
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, errors.New("file is empty")
	}

	return doc.Content[0], nil
}

func buildEditorOutline(contents string) ([]editorOutlineEntry, error) {
	root, err := parseEditorDocument(contents)
	if err != nil {
		return nil, err
	}

	entries := []editorOutlineEntry{}

	var walk func(node *yaml.Node, path []any, context []string, inWidgetList bool)
	walk = func(node *yaml.Node, path []any, context []string, inWidgetList bool) {
		switch node.Kind {
		case yaml.MappingNode:
			if include, ok := mappingIncludeValue(node); ok && inWidgetList {
				entries = append(entries, editorOutlineEntry{
					Path: clonePath(path), Include: include, Context: context, Line: node.Line,
				})
				return
			}

			widgetType := mappingScalar(node, "type")
			isWidget := inWidgetList && widgetType != ""

			if isWidget {
				entries = append(entries, outlineWidgetEntry(node, path, context, widgetType))
				label := widgetType
				if title := mappingScalar(node, "title"); title != "" {
					label = title
				}
				context = append(clonePathStrings(context), label)
			}

			if name := mappingScalar(node, "name"); name != "" && !isWidget {
				context = append(clonePathStrings(context), name)
			}

			for i := 0; i+1 < len(node.Content); i += 2 {
				key := node.Content[i].Value
				childContext := context
				if key == "head-widgets" {
					childContext = append(clonePathStrings(context), "Head widgets")
				}
				walk(node.Content[i+1], append(path, key), childContext, key == "widgets" || key == "head-widgets")
			}
		case yaml.SequenceNode:
			for i, item := range node.Content {
				childContext := context
				if len(path) > 0 && path[len(path)-1] == "columns" {
					childContext = append(clonePathStrings(context), fmt.Sprintf("Column %d", i+1))
				}

				if item.Kind == yaml.ScalarNode && strings.HasPrefix(item.Tag, "!include") && inWidgetList {
					entries = append(entries, editorOutlineEntry{
						Path: clonePath(append(path, i)), Include: item.Value, Context: childContext, Line: item.Line,
					})
					continue
				}

				walk(item, append(path, i), childContext, inWidgetList)
			}
		}
	}

	// an included file can be a bare list of widgets
	walk(root, []any{}, []string{}, root.Kind == yaml.SequenceNode)

	return entries, nil
}

func outlineWidgetEntry(node *yaml.Node, path []any, context []string, widgetType string) editorOutlineEntry {
	entry := editorOutlineEntry{
		Path:    clonePath(path),
		Type:    widgetType,
		Context: context,
		Line:    node.Line,
		Values:  map[string]any{},
		YAML:    map[string]string{},
	}

	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		entry.Keys = append(entry.Keys, key)

		var decoded any
		if err := value.Decode(&decoded); err == nil {
			entry.Values[key] = jsonSafe(decoded)
		}

		if value.Kind != yaml.ScalarNode {
			if text, err := encodeYAMLNode(value, 2); err == nil {
				entry.YAML[key] = text
			}
		}
	}

	return entry
}

func applyEditorWidgetEdit(contents string, path []any, changes []editorKeyChange) (string, error) {
	root, err := parseEditorDocument(contents)
	if err != nil {
		return "", err
	}

	target, parent, err := resolveEditorPath(root, path)
	if err != nil {
		return "", err
	}

	if target.Kind != yaml.MappingNode || parent == nil || parent.Kind != yaml.SequenceNode {
		return "", errors.New("path does not point to a widget")
	}

	indent := detectYAMLIndent(root)

	for _, change := range changes {
		if change.Key == "" || change.Key == "type" {
			return "", fmt.Errorf("key %q can't be changed", change.Key)
		}

		if change.Value.isNull() {
			deleteMappingKey(target, change.Key)
			continue
		}

		newValue, err := change.Value.toYAMLNode()
		if err != nil {
			return "", fmt.Errorf("%s: %w", change.Key, err)
		}

		setMappingKey(target, change.Key, newValue)
	}

	return spliceEditedMapping(contents, target, indent)
}

func spliceEditedMapping(contents string, node *yaml.Node, indent int) (string, error) {
	lines := strings.Split(contents, "\n")
	start := node.Line - 1
	if start < 0 || start >= len(lines) {
		return "", errors.New("widget position is out of range")
	}

	prefixEnd := node.Column - 1
	startLine := lines[start]
	if prefixEnd > len(startLine) || !strings.Contains(startLine[:prefixEnd], "-") {
		return "", errors.New("this widget's layout isn't supported by the form, edit it as YAML")
	}

	prefix := startLine[:prefixEnd]
	dashColumn := strings.Index(prefix, "-")

	end := start + 1
	for end < len(lines) {
		line := lines[end]
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && leadingSpaces(line) <= dashColumn {
			break
		}
		end++
	}

	// trailing blank lines and comments are left where they are, they're as
	// likely to describe whatever comes next
	for end > start+1 {
		trimmed := strings.TrimSpace(lines[end-1])
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			break
		}
		end--
	}

	// yaml attaches comments around the widget (above it, or trailing ones that
	// were left in place) to nodes inside it. Only keep comments that are
	// actually inside the replaced lines, or they'd end up duplicated.
	node.HeadComment = ""
	node.FootComment = ""
	keepCommentsFromLines(node, lines[start:end])

	encoded, err := encodeYAMLNode(node, indent)
	if err != nil {
		return "", err
	}

	encodedLines := strings.Split(strings.TrimRight(encoded, "\n"), "\n")
	encodedLines = trimCommentLines(encodedLines)
	if len(encodedLines) == 0 {
		return "", errors.New("widget became empty")
	}

	childIndent := strings.Repeat(" ", node.Column-1)
	replacement := make([]string, len(encodedLines))
	for i, line := range encodedLines {
		switch {
		case i == 0:
			replacement[i] = prefix + line
		case line == "":
			replacement[i] = ""
		default:
			replacement[i] = childIndent + line
		}
	}

	result := make([]string, 0, len(lines)-(end-start)+len(replacement))
	result = append(result, lines[:start]...)
	result = append(result, replacement...)
	result = append(result, lines[end:]...)

	output := strings.Join(result, "\n")
	if _, err := parseEditorDocument(output); err != nil {
		return "", fmt.Errorf("edit produced invalid YAML, edit it as YAML instead: %w", err)
	}

	return output, nil
}

func keepCommentsFromLines(node *yaml.Node, lines []string) {
	available := map[string]int{}
	for _, line := range lines {
		if i := strings.Index(line, "#"); i >= 0 {
			available[strings.TrimSpace(line[i:])]++
		}
	}

	filter := func(comment string) string {
		if comment == "" {
			return ""
		}
		kept := []string{}
		for _, line := range strings.Split(comment, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				kept = append(kept, line)
				continue
			}
			if available[trimmed] > 0 {
				available[trimmed]--
				kept = append(kept, line)
			}
		}
		return strings.Trim(strings.Join(kept, "\n"), "\n")
	}

	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		n.HeadComment = filter(n.HeadComment)
		n.LineComment = filter(n.LineComment)
		n.FootComment = filter(n.FootComment)
		for _, child := range n.Content {
			walk(child)
		}
	}
	walk(node)
}

func trimCommentLines(lines []string) []string {
	isComment := func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), "#")
	}

	for len(lines) > 0 && isComment(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && (isComment(lines[len(lines)-1]) || strings.TrimSpace(lines[len(lines)-1]) == "") {
		lines = lines[:len(lines)-1]
	}

	return lines
}

func resolveEditorPath(root *yaml.Node, path []any) (*yaml.Node, *yaml.Node, error) {
	var parent *yaml.Node
	node := root

	for _, segment := range path {
		parent = node

		switch s := segment.(type) {
		case string:
			if node.Kind != yaml.MappingNode {
				return nil, nil, fmt.Errorf("expected a mapping at %q", s)
			}
			_, value := findMappingKey(node, s)
			if value == nil {
				return nil, nil, fmt.Errorf("key %q not found", s)
			}
			node = value
		case float64:
			index := int(s)
			if node.Kind != yaml.SequenceNode || index < 0 || index >= len(node.Content) || float64(index) != s {
				return nil, nil, fmt.Errorf("index %v out of range", s)
			}
			node = node.Content[index]
		case int:
			if node.Kind != yaml.SequenceNode || s < 0 || s >= len(node.Content) {
				return nil, nil, fmt.Errorf("index %d out of range", s)
			}
			node = node.Content[s]
		default:
			return nil, nil, fmt.Errorf("invalid path segment %v", segment)
		}
	}

	return node, parent, nil
}

func findMappingKey(node *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i], node.Content[i+1]
		}
	}
	return nil, nil
}

func mappingScalar(node *yaml.Node, key string) string {
	_, value := findMappingKey(node, key)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}

func mappingIncludeValue(node *yaml.Node) (string, bool) {
	if len(node.Content) != 2 {
		return "", false
	}
	key := node.Content[0].Value
	if key != "$include" && key != "!include" {
		return "", false
	}
	return node.Content[1].Value, true
}

func deleteMappingKey(node *yaml.Node, key string) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			node.Content = append(node.Content[:i], node.Content[i+2:]...)
			return
		}
	}
}

func setMappingKey(node *yaml.Node, key string, value *yaml.Node) {
	keyNode, existing := findMappingKey(node, key)
	if existing == nil {
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			value,
		)
		return
	}

	merged := mergeYAMLNode(existing, value)
	for i := 1; i < len(node.Content); i += 2 {
		if node.Content[i-1] == keyNode {
			node.Content[i] = merged
			return
		}
	}
}

// Applies next onto prev, keeping prev's comments, key order and scalar
// styles wherever the shape didn't change
func mergeYAMLNode(prev, next *yaml.Node) *yaml.Node {
	if prev.Kind != next.Kind {
		next.HeadComment, next.LineComment, next.FootComment = prev.HeadComment, prev.LineComment, prev.FootComment
		return next
	}

	switch next.Kind {
	case yaml.ScalarNode:
		if prev.Value == next.Value && prev.Tag == next.Tag {
			return prev
		}
		// keep quoting style for strings, unless it's a block style and the
		// value no longer spans multiple lines
		if prev.Tag == next.Tag && prev.Tag == "!!str" {
			style := prev.Style
			if style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 && !strings.Contains(next.Value, "\n") {
				style = 0
			}
			prev.Style = style
		} else {
			prev.Style = next.Style
		}
		prev.Tag = next.Tag
		prev.Value = next.Value
		return prev
	case yaml.MappingNode:
		result := &yaml.Node{
			Kind: yaml.MappingNode, Tag: prev.Tag, Style: prev.Style,
			HeadComment: prev.HeadComment, LineComment: prev.LineComment, FootComment: prev.FootComment,
		}
		// existing keys keep their order, new ones go at the end
		for i := 0; i+1 < len(prev.Content); i += 2 {
			if _, nextValue := findMappingKey(next, prev.Content[i].Value); nextValue != nil {
				result.Content = append(result.Content, prev.Content[i], mergeYAMLNode(prev.Content[i+1], nextValue))
			}
		}
		for i := 0; i+1 < len(next.Content); i += 2 {
			if prevKey, _ := findMappingKey(prev, next.Content[i].Value); prevKey == nil {
				result.Content = append(result.Content, next.Content[i], next.Content[i+1])
			}
		}
		return result
	case yaml.SequenceNode:
		result := &yaml.Node{
			Kind: yaml.SequenceNode, Tag: prev.Tag, Style: prev.Style,
			HeadComment: prev.HeadComment, LineComment: prev.LineComment, FootComment: prev.FootComment,
		}
		for i, item := range next.Content {
			if i < len(prev.Content) {
				result.Content = append(result.Content, mergeYAMLNode(prev.Content[i], item))
			} else {
				result.Content = append(result.Content, item)
			}
		}
		return result
	}

	return next
}

func encodeYAMLNode(node *yaml.Node, indent int) (string, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(indent)
	if err := encoder.Encode(node); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Indentation of the first nested mapping found, so re-encoded widgets match the file
func detectYAMLIndent(root *yaml.Node) int {
	var find func(node *yaml.Node) int
	find = func(node *yaml.Node) int {
		if node.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				if value.Kind == yaml.MappingNode && value.Style&yaml.FlowStyle == 0 && len(value.Content) > 0 && value.Line > key.Line {
					if diff := value.Column - key.Column; diff >= 2 && diff <= 8 {
						return diff
					}
				}
				if found := find(value); found > 0 {
					return found
				}
			}
		}
		if node.Kind == yaml.SequenceNode {
			for _, item := range node.Content {
				if found := find(item); found > 0 {
					return found
				}
			}
		}
		return 0
	}

	if indent := find(root); indent > 0 {
		return indent
	}
	return 2
}

func leadingSpaces(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t"))
}

func clonePath(path []any) []any {
	return append([]any{}, path...)
}

func clonePathStrings(s []string) []string {
	return append([]string{}, s...)
}

// yaml decodes maps with any keys, which encoding/json can't handle
func jsonSafe(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = jsonSafe(item)
		}
		return v
	case map[any]any:
		converted := make(map[string]any, len(v))
		for k, item := range v {
			converted[fmt.Sprint(k)] = jsonSafe(item)
		}
		return converted
	case []any:
		for i, item := range v {
			v[i] = jsonSafe(item)
		}
		return v
	}
	return value
}

// A JSON value that remembers object key order, so new keys added through the
// form land in the order the form shows them
type orderedJSON struct {
	raw json.RawMessage
}

func (o *orderedJSON) UnmarshalJSON(data []byte) error {
	o.raw = append(json.RawMessage{}, data...)
	return nil
}

func (o orderedJSON) isNull() bool {
	trimmed := bytes.TrimSpace(o.raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func (o orderedJSON) toYAMLNode() (*yaml.Node, error) {
	decoder := json.NewDecoder(bytes.NewReader(o.raw))
	decoder.UseNumber()
	node, err := jsonTokensToYAMLNode(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after value")
	}
	return node, nil
}

func jsonTokensToYAMLNode(decoder *json.Decoder) (*yaml.Node, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}

	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, _ := keyToken.(string)
				value, err := jsonTokensToYAMLNode(decoder)
				if err != nil {
					return nil, err
				}
				node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}

			if len(node.Content) == 2 && node.Content[0].Value == "$yaml" {
				return yamlTextToNode(node.Content[1].Value)
			}
			return node, nil
		case '[':
			node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			for decoder.More() {
				item, err := jsonTokensToYAMLNode(decoder)
				if err != nil {
					return nil, err
				}
				node.Content = append(node.Content, item)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return node, nil
		}
	case string:
		node := &yaml.Node{}
		if err := node.Encode(t); err != nil {
			return nil, err
		}
		return node, nil
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(string(t), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(t)}, nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(t)}, nil
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}

	return nil, fmt.Errorf("unexpected JSON token %v", token)
}

func yamlTextToNode(text string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return doc.Content[0], nil
}

func (a *application) handleEditorOutlineRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, editorMaxRequestBytes)
	var req editorDocumentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeEditorError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "")
		return
	}

	entries, err := buildEditorOutline(req.Contents)
	if err != nil {
		writeEditorError(w, http.StatusUnprocessableEntity, err.Error(), "")
		return
	}

	writeEditorJSON(w, http.StatusOK, struct {
		Entries []editorOutlineEntry `json:"entries"`
	}{entries})
}

func (a *application) handleEditorWidgetEditRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, editorMaxRequestBytes)
	var req editorWidgetEditRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeEditorError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "")
		return
	}

	contents, err := applyEditorWidgetEdit(req.Contents, req.Path, req.Changes)
	if err != nil {
		writeEditorError(w, http.StatusUnprocessableEntity, err.Error(), "")
		return
	}

	writeEditorJSON(w, http.StatusOK, editorDocumentRequest{Contents: contents})
}
