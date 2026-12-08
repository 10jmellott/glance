const API = pageData.baseURL + "/api/editor";
const WRITE_HEADERS = { "Content-Type": "application/json", "X-Glance-Editor": "1" };

const filesEl = document.getElementById("editor-files");
const statusEl = document.getElementById("editor-status");
const textarea = document.getElementById("editor-textarea");
const validateButton = document.getElementById("editor-validate");
const saveButton = document.getElementById("editor-save");

const state = {
    files: [],        // as returned by the API
    edits: new Map(), // path -> edited contents
    active: null,     // path of the file shown in the textarea
    busy: false,
};

function setStatus(kind, message) {
    statusEl.dataset.kind = kind;
    statusEl.textContent = message;
}

function changedFiles() {
    return state.files
        .filter(f => state.edits.has(f.path) && state.edits.get(f.path) !== f.contents)
        .map(f => ({ path: f.path, contents: state.edits.get(f.path), hash: f.hash }));
}

function render() {
    filesEl.replaceChildren(...state.files.map(file => {
        const button = document.createElement("button");
        button.className = "editor-file";
        button.type = "button";
        button.role = "tab";
        button.textContent = file.path;
        button.disabled = !file.editable;
        button.title = file.editable ? "" : "Outside the config directory, edit it on disk";
        button.setAttribute("aria-selected", String(file.path === state.active));
        button.dataset.dirty = String(state.edits.has(file.path) && state.edits.get(file.path) !== file.contents);
        button.addEventListener("click", () => selectFile(file.path));
        return button;
    }));

    const hasChanges = changedFiles().length > 0;
    validateButton.disabled = state.busy || !hasChanges;
    saveButton.disabled = state.busy || !hasChanges;
    textarea.disabled = state.busy || state.active === null;
}

function selectFile(path) {
    const file = state.files.find(f => f.path === path);
    if (!file || !file.editable) return;

    state.active = path;
    textarea.value = state.edits.has(path) ? state.edits.get(path) : file.contents;
    render();
}

async function readJSON(response) {
    try {
        return await response.json();
    } catch {
        return { error: `Unexpected response (${response.status})` };
    }
}

function describeError(body) {
    return body.path ? `${body.path}: ${body.error}` : body.error;
}

async function load() {
    const response = await fetch(`${API}/config`, { cache: "no-store" });
    const body = await readJSON(response);

    if (!response.ok) {
        setStatus("error", describeError(body));
        return;
    }

    state.files = body.files;
    state.edits.clear();
    const main = state.files.find(f => f.main);
    state.active = null;
    if (main) selectFile(main.path);
    render();
}

async function send(method, url) {
    const files = changedFiles();
    if (files.length === 0) return null;

    state.busy = true;
    render();

    try {
        const response = await fetch(url, { method, headers: WRITE_HEADERS, body: JSON.stringify({ files }) });
        return { response, body: await readJSON(response) };
    } catch (e) {
        return { response: { ok: false }, body: { error: "Request failed: " + e.message } };
    } finally {
        state.busy = false;
        render();
    }
}

async function validate() {
    const result = await send("POST", `${API}/validate`);
    if (!result) return;

    if (result.response.ok) setStatus("ok", "Config is valid.");
    else setStatus("error", describeError(result.body));
}

async function waitForReload() {
    // the server restarts on reload, wait for it to go away and come back
    const deadline = Date.now() + 15000;
    await new Promise(r => setTimeout(r, 800));

    while (Date.now() < deadline) {
        try {
            const response = await fetch(pageData.baseURL + "/api/healthz", { cache: "no-store" });
            if (response.ok) return true;
        } catch {}
        await new Promise(r => setTimeout(r, 500));
    }

    return false;
}

async function save() {
    const result = await send("PUT", `${API}/config`);
    if (!result) return;

    if (!result.response.ok) {
        setStatus("error", describeError(result.body));
        return;
    }

    const active = state.active;
    state.files = result.body.files;
    state.edits.clear();
    selectFile(state.files.some(f => f.path === active) ? active : state.files.find(f => f.main)?.path);

    if (result.body.reload === "restart-required") {
        setStatus("info", "Saved. File watching isn't available, restart Glance to apply the changes.");
        return;
    }

    state.busy = true;
    setStatus("info", "Saved. Reloading…");
    render();

    const back = await waitForReload();
    state.busy = false;
    render();
    setStatus(back ? "ok" : "error", back ? "Saved and reloaded." : "Saved, but Glance didn't come back within 15 seconds. Check its logs.");
}

textarea.addEventListener("input", () => {
    if (state.active === null) return;
    state.edits.set(state.active, textarea.value);
    statusEl.textContent = "";
    render();
});

textarea.addEventListener("keydown", e => {
    if (e.key === "Tab" && !e.shiftKey) {
        e.preventDefault();
        textarea.setRangeText("  ", textarea.selectionStart, textarea.selectionEnd, "end");
        textarea.dispatchEvent(new Event("input"));
    } else if (e.key === "s" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        if (!saveButton.disabled) save();
    }
});

window.addEventListener("beforeunload", e => {
    if (changedFiles().length > 0) e.preventDefault();
});

validateButton.addEventListener("click", validate);
saveButton.addEventListener("click", save);

load();
