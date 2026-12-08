package glance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"
)

// Structural edits for the editor. Every operation works on the text of a
// single file and only rewrites the lines it has to: a key's block when setting
// a value, an item's block when adding, removing or moving list items. Anything
// outside of those lines (comments, blank lines, formatting) stays as it was.

type editorOp struct {
	Op string `json:"op"`
	// set: the mapping to change. insert: the list to insert into.
	// remove, move, duplicate: the list item.
	Path []any `json:"path"`
	// move: the list to move the item into
	To []any `json:"to,omitempty"`
	// insert, move: position in the target list, after the item was removed
	// when moving within the same list. Omitted means the end.
	Index   *int              `json:"index,omitempty"`
	Changes []editorKeyChange `json:"changes,omitempty"`
	Value   orderedJSON       `json:"value"`
}

type editorApplyRequest struct {
	Contents string     `json:"contents"`
	Ops      []editorOp `json:"ops"`
}

func applyEditorOps(contents string, ops []editorOp) (string, error) {
	var err error
	for i, op := range ops {
		contents, err = applyEditorOp(contents, op)
		if err != nil {
			if len(ops) > 1 {
				return "", fmt.Errorf("operation %d (%s): %w", i+1, op.Op, err)
			}
			return "", err
		}
	}

	if _, err := parseEditorDocument(contents); err != nil {
		return "", fmt.Errorf("edit produced invalid YAML, edit it as YAML instead: %w", err)
	}

	return contents, nil
}

func applyEditorOp(contents string, op editorOp) (string, error) {
	switch op.Op {
	case "set":
		for _, change := range op.Changes {
			var err error
			contents, err = setEditorKey(contents, op.Path, change.Key, change.Value)
			if err != nil {
				return "", fmt.Errorf("%s: %w", change.Key, err)
			}
		}
		return contents, nil
	case "insert":
		node, err := op.Value.toYAMLNode()
		if err != nil {
			return "", err
		}
		return insertEditorItem(contents, op.Path, op.Index, node, nil)
	case "remove":
		return removeEditorItem(contents, op.Path)
	case "move":
		return moveEditorItem(contents, op.Path, op.To, op.Index)
	case "duplicate":
		return duplicateEditorItem(contents, op.Path)
	}

	return "", fmt.Errorf("unknown operation %q", op.Op)
}

//
// Setting keys
//

func setEditorKey(contents string, path []any, key string, value orderedJSON) (string, error) {
	if key == "" {
		return "", errors.New("empty key")
	}

	root, err := parseEditorDocument(contents)
	if err != nil {
		return "", err
	}

	mapping, _, err := resolveEditorPath(root, path)
	if err != nil || isNullNode(mapping) {
		// the mapping doesn't exist yet, set it on its parent instead
		if value.isNull() {
			return contents, nil
		}
		if len(path) == 0 {
			return "", errors.New("file is empty")
		}
		parentKey, ok := path[len(path)-1].(string)
		if !ok {
			return "", fmt.Errorf("path does not exist: %v", path)
		}
		wrapped, err := json.Marshal(map[string]json.RawMessage{key: value.raw})
		if err != nil {
			return "", err
		}
		return setEditorKey(contents, path[:len(path)-1], parentKey, orderedJSON{raw: wrapped})
	}

	if mapping.Kind != yaml.MappingNode {
		return "", fmt.Errorf("path does not point to a mapping")
	}

	if mapping.Style&yaml.FlowStyle != 0 {
		return "", errors.New("single-line mappings can't be edited in the form, edit it as YAML")
	}

	lines := strings.Split(contents, "\n")
	keyIndex := -1
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			keyIndex = i
			break
		}
	}

	if value.isNull() {
		if keyIndex < 0 {
			return contents, nil
		}
		return deleteKeyBlock(lines, mapping, keyIndex)
	}

	newValue, err := value.toYAMLNode()
	if err != nil {
		return "", err
	}

	indent := detectYAMLIndent(root)

	if keyIndex >= 0 {
		keyNode, oldValue := mapping.Content[keyIndex], mapping.Content[keyIndex+1]
		start, end, prefix, err := keyBlockRange(lines, keyNode)
		if err != nil {
			return "", err
		}

		merged := mergeYAMLNode(oldValue, newValue)
		pair := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{keyNode, merged}}
		keyNode.HeadComment = ""
		keepCommentsFromLines(pair, lines[start:end])

		block, err := encodeYAMLBlock(pair, indent, prefix, keyNode.Column-1)
		if err != nil {
			return "", err
		}

		return spliceLines(lines, start, end, block), nil
	}

	// a new key goes after the last one, except at the top level of the main
	// config where it goes above pages so that pages stay at the bottom
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	pair := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{keyNode, newValue}}

	if len(mapping.Content) == 0 {
		return "", errors.New("can't add keys to an empty mapping, edit it as YAML")
	}

	column := mapping.Content[0].Column - 1
	block, err := encodeYAMLBlock(pair, indent, strings.Repeat(" ", column), column)
	if err != nil {
		return "", err
	}

	if mapping == root {
		if _, pagesValue := findMappingKey(root, "pages"); pagesValue != nil {
			for i := 0; i+1 < len(root.Content); i += 2 {
				if root.Content[i].Value == "pages" {
					at := root.Content[i].Line - 1
					at -= leadingCommentLines(lines, at, 0)
					return spliceLines(lines, at, at, append(block, "")), nil
				}
			}
		}
	}

	// a widget's title reads best right below its type
	if key == "title" && len(mapping.Content) > 2 && mapping.Content[0].Value == "type" {
		_, end, _, err := keyBlockRange(lines, mapping.Content[0])
		if err != nil {
			return "", err
		}
		return spliceLines(lines, end, end, block), nil
	}

	lastKey := mapping.Content[len(mapping.Content)-2]
	_, end, _, err := keyBlockRange(lines, lastKey)
	if err != nil {
		return "", err
	}

	return spliceLines(lines, end, end, block), nil
}

func deleteKeyBlock(lines []string, mapping *yaml.Node, keyIndex int) (string, error) {
	keyNode := mapping.Content[keyIndex]
	start, end, prefix, err := keyBlockRange(lines, keyNode)
	if err != nil {
		return "", err
	}

	// the first key of a list item shares its line with the dash, so the next
	// key has to move up onto that line
	if strings.Contains(prefix, "-") {
		if len(mapping.Content) <= 2 {
			return "", errors.New("can't remove the only key of a list item")
		}
		next := lines[end]
		column := keyNode.Column - 1
		if leadingSpaces(next) != column {
			return "", errors.New("can't remove this key in the form, edit it as YAML")
		}
		lines[end] = prefix + next[column:]
	}

	return spliceLines(lines, start, end, nil), nil
}

// Lines covered by a key and its value: from the key's line through every
// following line that is indented further than the key, minus trailing blank
// lines and comments. prefix is whatever precedes the key on its line.
func keyBlockRange(lines []string, keyNode *yaml.Node) (int, int, string, error) {
	start := keyNode.Line - 1
	column := keyNode.Column - 1
	if start < 0 || start >= len(lines) || column > len(lines[start]) {
		return 0, 0, "", errors.New("key position is out of range")
	}

	end := blockEnd(lines, start, column)
	return start, end, lines[start][:column], nil
}

// Index right after the block that starts at line start, where the block
// continues while lines are blank or indented further than column
func blockEnd(lines []string, start, column int) int {
	end := start + 1
	for end < len(lines) {
		if strings.TrimSpace(lines[end]) != "" && leadingSpaces(lines[end]) <= column {
			break
		}
		end++
	}

	for end > start+1 {
		trimmed := strings.TrimSpace(lines[end-1])
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			break
		}
		end--
	}

	return end
}

// Number of comment lines directly above line at, indented at least column
func leadingCommentLines(lines []string, at, column int) int {
	count := 0
	for i := at - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, "#") || leadingSpaces(lines[i]) < column {
			break
		}
		count++
	}
	return count
}

// Encodes node and indents it so that its first line follows firstPrefix and
// the rest start at column
func encodeYAMLBlock(node *yaml.Node, indent int, firstPrefix string, column int) ([]string, error) {
	encoded, err := encodeYAMLNode(node, indent)
	if err != nil {
		return nil, err
	}

	encodedLines := trimCommentLines(strings.Split(strings.TrimRight(encoded, "\n"), "\n"))
	if len(encodedLines) == 0 {
		return nil, errors.New("value encoded to nothing")
	}

	pad := strings.Repeat(" ", column)
	block := make([]string, len(encodedLines))
	for i, line := range encodedLines {
		switch {
		case i == 0:
			block[i] = firstPrefix + line
		case line == "":
			block[i] = ""
		default:
			block[i] = pad + line
		}
	}

	return block, nil
}

func spliceLines(lines []string, start, end int, replacement []string) string {
	result := make([]string, 0, len(lines)-(end-start)+len(replacement))
	result = append(result, lines[:start]...)
	result = append(result, replacement...)
	result = append(result, lines[end:]...)
	return strings.Join(result, "\n")
}

func isNullNode(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!null"
}

//
// List items
//

type itemBlock struct {
	start     int // first line, including comments directly above the item
	itemStart int // line with the dash
	end       int
	dash      int // column of the dash
	gap       int // distance from the dash to the item's content
}

func listItemBlock(lines []string, item *yaml.Node) (itemBlock, error) {
	line := item.Line - 1
	column := item.Column - 1
	if line < 0 || line >= len(lines) || column > len(lines[line]) {
		return itemBlock{}, errors.New("item position is out of range")
	}

	dash := strings.LastIndex(lines[line][:column], "-")
	if dash < 0 || strings.TrimSpace(lines[line][:dash]) != "" {
		return itemBlock{}, errors.New("this list's layout isn't supported by the form, edit it as YAML")
	}

	return itemBlock{
		start:     line - leadingCommentLines(lines, line, dash),
		itemStart: line,
		end:       blockEnd(lines, line, dash),
		dash:      dash,
		gap:       column - dash,
	}, nil
}

func resolveListItem(root *yaml.Node, path []any) (*yaml.Node, *yaml.Node, int, error) {
	if len(path) == 0 {
		return nil, nil, 0, errors.New("empty path")
	}

	item, list, err := resolveEditorPath(root, path)
	if err != nil {
		return nil, nil, 0, err
	}

	if list == nil || list.Kind != yaml.SequenceNode {
		return nil, nil, 0, errors.New("path does not point to a list item")
	}

	if list.Style&yaml.FlowStyle != 0 {
		return nil, nil, 0, errors.New("single-line lists can't be edited in the form, edit it as YAML")
	}

	index := 0
	for i, child := range list.Content {
		if child == item {
			index = i
		}
	}

	return item, list, index, nil
}

func removeEditorItem(contents string, path []any) (string, error) {
	_, block, _, err := extractEditorItem(contents, path)
	if err != nil {
		return "", err
	}

	lines := strings.Split(contents, "\n")
	start, end := block.start, block.end

	// take the blank line that separated the item from the next one with it,
	// unless that would join the previous item with whatever comes after
	if end < len(lines) && strings.TrimSpace(lines[end]) == "" {
		index, _ := pathIndex(path[len(path)-1])
		if index == 0 || (start > 0 && strings.TrimSpace(lines[start-1]) == "") {
			end++
		}
	}

	return spliceLines(lines, start, end, nil), nil
}

// Returns the lines of a list item, including comments directly above it
func extractEditorItem(contents string, path []any) ([]string, itemBlock, *yaml.Node, error) {
	root, err := parseEditorDocument(contents)
	if err != nil {
		return nil, itemBlock{}, nil, err
	}

	item, _, _, err := resolveListItem(root, path)
	if err != nil {
		return nil, itemBlock{}, nil, err
	}

	lines := strings.Split(contents, "\n")
	block, err := listItemBlock(lines, item)
	if err != nil {
		return nil, itemBlock{}, nil, err
	}

	return append([]string{}, lines[block.start:block.end]...), block, item, nil
}

// Inserts either a node or, when block is non-nil, raw item lines (whose dash
// sits at column blockDash) into the list at path
func insertEditorItem(contents string, path []any, index *int, node *yaml.Node, raw *rawItem) (string, error) {
	root, err := parseEditorDocument(contents)
	if err != nil {
		return "", err
	}

	list, _, err := resolveEditorPath(root, path)
	if err != nil || isNullNode(list) || (list.Kind == yaml.SequenceNode && len(list.Content) == 0) {
		// the list doesn't exist or is empty, set it as a whole on its parent
		if len(path) == 0 {
			return "", errors.New("file is empty")
		}
		parentKey, ok := path[len(path)-1].(string)
		if !ok {
			return "", fmt.Errorf("path does not exist: %v", path)
		}

		if raw != nil {
			if node, err = raw.toNode(); err != nil {
				return "", err
			}
		}

		listNode := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{node}}
		encoded, err := encodeYAMLNode(listNode, 2)
		if err != nil {
			return "", err
		}
		value, err := json.Marshal(map[string]string{"$yaml": encoded})
		if err != nil {
			return "", err
		}
		return setEditorKey(contents, path[:len(path)-1], parentKey, orderedJSON{raw: value})
	}

	if list.Kind != yaml.SequenceNode {
		return "", errors.New("path does not point to a list")
	}
	if list.Style&yaml.FlowStyle != 0 {
		return "", errors.New("single-line lists can't be edited in the form, edit it as YAML")
	}

	lines := strings.Split(contents, "\n")
	blocks := make([]itemBlock, len(list.Content))
	for i, item := range list.Content {
		if blocks[i], err = listItemBlock(lines, item); err != nil {
			return "", err
		}
	}

	position := len(blocks)
	if index != nil && *index >= 0 && *index < len(blocks) {
		position = *index
	}

	reference := blocks[0]
	var itemLines []string
	if raw != nil {
		itemLines = raw.reindent(reference.dash)
	} else {
		pad := strings.Repeat(" ", reference.dash)
		firstPrefix := pad + "-" + strings.Repeat(" ", max(reference.gap-1, 1))
		itemLines, err = encodeYAMLBlock(node, detectYAMLIndent(root), firstPrefix, reference.dash+max(reference.gap, 2))
		if err != nil {
			return "", err
		}
	}

	// keep blank lines between items if the list uses them, or with a single
	// item, if that item's contents do
	spaced := false
	if len(blocks) > 1 {
		spaced = blocks[1].start > 0 && strings.TrimSpace(lines[blocks[1].start-1]) == ""
	} else {
		for _, line := range lines[blocks[0].itemStart:blocks[0].end] {
			if strings.TrimSpace(line) == "" {
				spaced = true
				break
			}
		}
	}

	var at int
	if position < len(blocks) {
		at = blocks[position].start
		if spaced {
			itemLines = append(itemLines, "")
		}
	} else {
		at = blocks[len(blocks)-1].end
		if spaced {
			itemLines = append([]string{""}, itemLines...)
		}
	}

	return spliceLines(lines, at, at, itemLines), nil
}

type rawItem struct {
	lines []string
	dash  int
}

func (r *rawItem) reindent(dash int) []string {
	shift := dash - r.dash
	out := make([]string, len(r.lines))
	for i, line := range r.lines {
		switch {
		case strings.TrimSpace(line) == "":
			out[i] = ""
		case shift >= 0:
			out[i] = strings.Repeat(" ", shift) + line
		default:
			out[i] = line[min(-shift, leadingSpaces(line)):]
		}
	}
	return out
}

func (r *rawItem) toNode() (*yaml.Node, error) {
	list, err := yamlTextToNode(strings.Join(r.reindent(0), "\n"))
	if err != nil {
		return nil, err
	}
	if list.Kind != yaml.SequenceNode || len(list.Content) != 1 {
		return nil, errors.New("item could not be moved")
	}
	return list.Content[0], nil
}

func duplicateEditorItem(contents string, path []any) (string, error) {
	lines, block, _, err := extractEditorItem(contents, path)
	if err != nil {
		return "", err
	}

	// leave comments above the original
	lines = lines[block.itemStart-block.start:]

	index := path[len(path)-1]
	next, ok := pathIndex(index)
	if !ok {
		return "", errors.New("path does not point to a list item")
	}
	next++

	return insertEditorItem(contents, path[:len(path)-1], &next, nil, &rawItem{lines: lines, dash: block.dash})
}

func moveEditorItem(contents string, from, to []any, index *int) (string, error) {
	lines, block, _, err := extractEditorItem(contents, from)
	if err != nil {
		return "", err
	}

	if pathHasPrefix(to, from) {
		return "", errors.New("can't move an item into itself")
	}

	contents, err = removeEditorItem(contents, from)
	if err != nil {
		return "", err
	}

	// removing the item shifts the indexes of the items after it
	listPath := from[:len(from)-1]
	removedAt, _ := pathIndex(from[len(from)-1])
	if len(to) > len(listPath) && pathHasPrefix(to, listPath) {
		if i, ok := pathIndex(to[len(listPath)]); ok && i > removedAt {
			to = clonePath(to)
			to[len(listPath)] = i - 1
		}
	}

	return insertEditorItem(contents, to, index, nil, &rawItem{lines: lines, dash: block.dash})
}

func pathIndex(segment any) (int, bool) {
	switch v := segment.(type) {
	case int:
		return v, true
	case float64:
		return int(v), float64(int(v)) == v
	}
	return 0, false
}

func pathHasPrefix(path, prefix []any) bool {
	if len(path) < len(prefix) {
		return false
	}
	for i := range prefix {
		a, aIsIndex := pathIndex(path[i])
		b, bIsIndex := pathIndex(prefix[i])
		if aIsIndex != bIsIndex {
			return false
		}
		if aIsIndex {
			if a != b {
				return false
			}
		} else if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

func (a *application) handleEditorApplyRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, editorMaxRequestBytes)
	var req editorApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeEditorError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "")
		return
	}

	contents, err := applyEditorOps(req.Contents, req.Ops)
	if err != nil {
		writeEditorError(w, http.StatusUnprocessableEntity, err.Error(), "")
		return
	}

	model, err := buildEditorModel(contents)
	if err != nil {
		writeEditorError(w, http.StatusUnprocessableEntity, err.Error(), "")
		return
	}

	writeEditorJSON(w, http.StatusOK, struct {
		Contents string       `json:"contents"`
		Model    *editorModel `json:"model"`
	}{contents, model})
}
