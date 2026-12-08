package glance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const editorPageSlug = "editor"
const editorMaxRequestBytes = 4 << 20 // 4 MiB
const editorWriteHeader = "X-Glance-Editor"

// Delay between responding to a save and triggering the reload, since the
// reload closes the server and with it any connection that's still open
const editorReloadDelay = 300 * time.Millisecond

// Serializes saves across reloads, the application gets recreated on every
// reload so this can't live on it
var editorWriteMu sync.Mutex

type editorFile struct {
	// Relative to the directory of the main config file when inside it,
	// otherwise absolute. Used as the file's identifier by the API.
	Path     string `json:"path"`
	Main     bool   `json:"main,omitempty"`
	Editable bool   `json:"editable"`
	Contents string `json:"contents,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

type editorConfigResponse struct {
	Files  []editorFile `json:"files"`
	Reload string       `json:"reload,omitempty"`
}

type editorFileChange struct {
	Path     string `json:"path"`
	Contents string `json:"contents"`
	// Hash of the file's contents as last read by the client, required when
	// saving so that changes made outside the editor aren't overwritten
	Hash string `json:"hash"`
}

type editorChangeRequest struct {
	Files []editorFileChange `json:"files"`
}

type editorErrorResponse struct {
	Error string `json:"error"`
	Path  string `json:"path,omitempty"`
}

var editorPageTemplate = mustParseTemplate("editor.html")

func (a *application) registerEditorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /"+editorPageSlug, a.handleEditorPageRequest)
	mux.HandleFunc("GET /api/editor/config", a.handleEditorConfigRequest)
	mux.HandleFunc("POST /api/editor/validate", a.handleEditorValidateRequest)
	mux.HandleFunc("PUT /api/editor/config", a.handleEditorSaveRequest)
	mux.HandleFunc("GET /api/editor/schema", a.handleEditorSchemaRequest)
	mux.HandleFunc("POST /api/editor/model", a.handleEditorModelRequest)
	mux.HandleFunc("POST /api/editor/apply", a.handleEditorApplyRequest)
	mux.HandleFunc("GET /api/editor/variables", a.handleEditorVariablesRequest)
}

// Returns true if the request may use the editor, otherwise writes an error response
func (a *application) checkEditorAccess(w http.ResponseWriter, r *http.Request) bool {
	if !a.Config.Editor.Enabled {
		writeEditorError(w, http.StatusNotFound, "editor is not enabled", "")
		return false
	}

	if !a.RequiresAuth {
		if a.Config.Editor.AllowUnauthenticated {
			return true
		}

		writeEditorError(w, http.StatusForbidden, "editor requires authentication", "")
		return false
	}

	username, ok := a.authorizedUsername(w, r)
	if !ok {
		writeEditorError(w, http.StatusUnauthorized, "unauthorized", "")
		return false
	}

	if user := a.Config.Auth.Users[username]; user == nil || !user.Admin {
		writeEditorError(w, http.StatusForbidden, "editor access requires an admin user", "")
		return false
	}

	return true
}

func (a *application) handleEditorPageRequest(w http.ResponseWriter, r *http.Request) {
	if a.RequiresAuth && !a.isAuthorized(w, r) {
		http.Redirect(w, r, a.Config.Server.BaseURL+"/login", http.StatusSeeOther)
		return
	}

	if !a.checkEditorAccess(w, r) {
		return
	}

	data := templateData{App: a}
	a.populateTemplateRequestData(&data.Request, r)

	var responseBytes bytes.Buffer
	if err := editorPageTemplate.Execute(&responseBytes, data); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(err.Error()))
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Write(responseBytes.Bytes())
}

// Whether to show the editor button, the editor's own routes still check access on every request
func (a *application) canUseEditor(r *http.Request) bool {
	if !a.Config.Editor.Enabled {
		return false
	}

	if !a.RequiresAuth {
		return a.Config.Editor.AllowUnauthenticated
	}

	username, _, ok := a.sessionUsername(r)
	if !ok {
		return false
	}

	user := a.Config.Auth.Users[username]
	return user != nil && user.Admin
}

// Mutating requests must carry a custom header. Browsers won't send one
// cross-origin without a CORS preflight, which we never approve.
func checkEditorWriteHeader(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get(editorWriteHeader) != "1" {
		writeEditorError(w, http.StatusForbidden, "missing "+editorWriteHeader+" header", "")
		return false
	}

	return true
}

func (a *application) handleEditorConfigRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) {
		return
	}

	files, err := readEditorFiles(a.configPath)
	if err != nil {
		writeEditorError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}

	writeEditorJSON(w, http.StatusOK, editorConfigResponse{Files: files})
}

func (a *application) handleEditorValidateRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	req, ok := decodeEditorChangeRequest(w, r)
	if !ok {
		return
	}

	if _, status, errResp := prepareEditorChanges(a.configPath, req, false); errResp != nil {
		writeEditorJSON(w, status, errResp)
		return
	}

	writeEditorJSON(w, http.StatusOK, struct {
		Valid bool `json:"valid"`
	}{true})
}

func (a *application) handleEditorSaveRequest(w http.ResponseWriter, r *http.Request) {
	if !a.checkEditorAccess(w, r) || !checkEditorWriteHeader(w, r) {
		return
	}

	req, ok := decodeEditorChangeRequest(w, r)
	if !ok {
		return
	}

	editorWriteMu.Lock()
	defer editorWriteMu.Unlock()

	changes, status, errResp := prepareEditorChanges(a.configPath, req, true)
	if errResp != nil {
		writeEditorJSON(w, status, errResp)
		return
	}

	for _, change := range changes {
		if err := writeConfigFileWithBackup(change.absPath, []byte(change.contents)); err != nil {
			log.Printf("Editor failed to write %s: %v", change.absPath, err)
			writeEditorError(w, http.StatusInternalServerError, "writing file: "+err.Error(), change.path)
			return
		}
	}

	log.Printf("Config saved from the editor (%d file(s))", len(changes))

	files, err := readEditorFiles(a.configPath)
	if err != nil {
		writeEditorError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}

	reload := "restart-required"
	if a.triggerConfigReload != nil {
		reload = "scheduled"
	}

	writeEditorJSON(w, http.StatusOK, editorConfigResponse{Files: files, Reload: reload})

	if a.triggerConfigReload != nil {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}

		trigger := a.triggerConfigReload
		time.AfterFunc(editorReloadDelay, func() { trigger() })
	}
}

func decodeEditorChangeRequest(w http.ResponseWriter, r *http.Request) (*editorChangeRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, editorMaxRequestBytes)

	req := &editorChangeRequest{}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		writeEditorError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "")
		return nil, false
	}

	if len(req.Files) == 0 {
		writeEditorError(w, http.StatusBadRequest, "no files provided", "")
		return nil, false
	}

	return req, true
}

type preparedEditorChange struct {
	path     string
	absPath  string
	contents string
}

// Checks that every changed file is part of the current config and editable, that
// none were modified since the client read them (when checkHashes is true), and that
// the resulting config is valid. Returns a non-nil error response on failure.
func prepareEditorChanges(
	configPath string,
	req *editorChangeRequest,
	checkHashes bool,
) ([]preparedEditorChange, int, *editorErrorResponse) {
	mainAbsPath, configDir, err := editorConfigPaths(configPath)
	if err != nil {
		return nil, http.StatusInternalServerError, &editorErrorResponse{Error: err.Error()}
	}

	_, currentIncludes, err := parseYAMLIncludes(mainAbsPath)
	if err != nil {
		// the config on disk may be broken (e.g. a missing include), in which case
		// still allow editing the main file to fix it
		currentIncludes = map[string]struct{}{}
	}
	currentIncludes[mainAbsPath] = struct{}{}

	pathToAbs := make(map[string]string, len(currentIncludes))
	for absPath := range currentIncludes {
		pathToAbs[editorDisplayPath(absPath, configDir)] = absPath
	}

	overlay := make(map[string][]byte, len(req.Files))
	changes := make([]preparedEditorChange, 0, len(req.Files))

	for _, file := range req.Files {
		absPath, ok := pathToAbs[file.Path]
		if !ok {
			return nil, http.StatusBadRequest, &editorErrorResponse{
				Error: "file is not part of the current config",
				Path:  file.Path,
			}
		}

		if !isPathInsideDir(absPath, configDir) {
			return nil, http.StatusBadRequest, &editorErrorResponse{
				Error: "file is outside of the config directory and can't be edited",
				Path:  file.Path,
			}
		}

		if _, duplicate := overlay[absPath]; duplicate {
			return nil, http.StatusBadRequest, &editorErrorResponse{Error: "file provided more than once", Path: file.Path}
		}

		if checkHashes {
			current, err := os.ReadFile(absPath)
			if err != nil {
				return nil, http.StatusInternalServerError, &editorErrorResponse{Error: "reading file: " + err.Error(), Path: file.Path}
			}

			if file.Hash == "" || file.Hash != hashEditorContents(current) {
				return nil, http.StatusConflict, &editorErrorResponse{
					Error: "file was modified since it was loaded, reload it and reapply your changes",
					Path:  file.Path,
				}
			}
		}

		overlay[absPath] = []byte(file.Contents)
		changes = append(changes, preparedEditorChange{
			path:     file.Path,
			absPath:  absPath,
			contents: file.Contents,
		})
	}

	readFile := func(path string) ([]byte, error) {
		if contents, ok := overlay[filepath.Clean(path)]; ok {
			return contents, nil
		}
		return os.ReadFile(path)
	}

	contents, newIncludes, err := parseYAMLIncludesWithReader(mainAbsPath, readFile)
	if err != nil {
		return nil, http.StatusUnprocessableEntity, &editorErrorResponse{Error: err.Error()}
	}

	// don't let the editor pull in new files from outside the config directory,
	// otherwise it could be used to read arbitrary files through include errors
	for includePath := range newIncludes {
		if _, existing := currentIncludes[includePath]; existing {
			continue
		}

		if !isPathInsideDir(includePath, configDir) {
			return nil, http.StatusUnprocessableEntity, &editorErrorResponse{
				Error: fmt.Sprintf("new includes must be inside the config directory: %s", includePath),
			}
		}
	}

	if err := validateConfigContents(contents); err != nil {
		return nil, http.StatusUnprocessableEntity, &editorErrorResponse{Error: err.Error()}
	}

	return changes, http.StatusOK, nil
}

// Runs the same checks as starting up with the config would, minus actually serving it
func validateConfigContents(contents []byte) error {
	config, err := newConfigFromYAML(contents)
	if err != nil {
		return err
	}

	if _, err := newApplication(config); err != nil {
		return err
	}

	return nil
}

func readEditorFiles(configPath string) ([]editorFile, error) {
	mainAbsPath, configDir, err := editorConfigPaths(configPath)
	if err != nil {
		return nil, err
	}

	_, includes, err := parseYAMLIncludes(mainAbsPath)
	if err != nil {
		includes = map[string]struct{}{}
	}
	includes[mainAbsPath] = struct{}{}

	files := make([]editorFile, 0, len(includes))
	for absPath := range includes {
		file := editorFile{
			Path:     editorDisplayPath(absPath, configDir),
			Main:     absPath == mainAbsPath,
			Editable: isPathInsideDir(absPath, configDir),
		}

		if file.Editable {
			contents, err := os.ReadFile(absPath)
			if err != nil {
				if !file.Main && errors.Is(err, os.ErrNotExist) {
					file.Editable = false
					files = append(files, file)
					continue
				}
				return nil, fmt.Errorf("reading %s: %w", file.Path, err)
			}

			file.Contents = string(contents)
			file.Hash = hashEditorContents(contents)
		}

		files = append(files, file)
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].Main != files[j].Main {
			return files[i].Main
		}
		return files[i].Path < files[j].Path
	})

	return files, nil
}

func editorConfigPaths(configPath string) (string, string, error) {
	if configPath == "" {
		return "", "", errors.New("config path is not known")
	}

	mainAbsPath, err := filepath.Abs(configPath)
	if err != nil {
		return "", "", fmt.Errorf("getting absolute path of config: %w", err)
	}

	return mainAbsPath, filepath.Dir(mainAbsPath), nil
}

func editorDisplayPath(absPath, configDir string) string {
	if isPathInsideDir(absPath, configDir) {
		if rel, err := filepath.Rel(configDir, absPath); err == nil {
			return filepath.ToSlash(rel)
		}
	}

	return absPath
}

func isPathInsideDir(path, dir string) bool {
	rel, err := filepath.Rel(dir, filepath.Clean(path))
	if err != nil {
		return false
	}

	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func hashEditorContents(contents []byte) string {
	sum := sha256.Sum256(contents)
	return hex.EncodeToString(sum[:])
}

// Writes in place rather than through a rename so that file ownership is kept
// and single-file bind mounts (which can't be renamed over) keep working. The
// previous contents are kept next to the file with a .bak suffix.
func writeConfigFileWithBackup(path string, contents []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	previous, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	if err := os.WriteFile(path+".bak", previous, info.Mode().Perm()); err != nil {
		return fmt.Errorf("writing backup: %w", err)
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}

	if _, err := file.Write(contents); err != nil {
		file.Close()
		return err
	}

	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}

	return file.Close()
}

func writeEditorJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeEditorError(w http.ResponseWriter, status int, message, path string) {
	writeEditorJSON(w, status, editorErrorResponse{Error: message, Path: path})
}
