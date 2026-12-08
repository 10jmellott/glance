package glance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// YAML helpers shared by the editor's model and operations

type editorDocumentRequest struct {
	Contents string `json:"contents"`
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
			Kind: yaml.MappingNode, Tag: prev.Tag, Style: collectionStyle(prev, next),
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
			Kind: yaml.SequenceNode, Tag: prev.Tag, Style: collectionStyle(prev, next),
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

// An empty collection is usually written as [] or {}, which shouldn't turn
// the filled one into a single-line flow collection
func collectionStyle(prev, next *yaml.Node) yaml.Style {
	if len(prev.Content) == 0 {
		return next.Style
	}
	return prev.Style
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
