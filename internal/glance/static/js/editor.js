const API = pageData.baseURL + "/api/editor";
const WRITE_HEADERS = { "Content-Type": "application/json", "X-Glance-Editor": "1" };

const filesEl = document.getElementById("editor-files");
const statusEl = document.getElementById("editor-status");
const textarea = document.getElementById("editor-textarea");
const validateButton = document.getElementById("editor-validate");
const saveButton = document.getElementById("editor-save");

const formView = document.getElementById("editor-form-view");
const yamlView = document.getElementById("editor-yaml-view");
const outlineEl = document.getElementById("editor-outline");
const formEl = document.getElementById("editor-form");
const viewButtons = document.querySelectorAll(".editor-view");

const state = {
    files: [],        // as returned by the API
    edits: new Map(), // path -> edited contents
    active: null,     // path of the file shown in the textarea
    busy: false,
    view: "yaml",
    schema: null,     // widget type -> fields
    outline: [],
    selected: null,   // JSON of the selected widget's path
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

function currentContents() {
    const file = state.files.find(f => f.path === state.active);
    if (!file) return "";
    return state.edits.has(file.path) ? state.edits.get(file.path) : file.contents;
}

function selectFile(path) {
    const file = state.files.find(f => f.path === path);
    if (!file || !file.editable) return;

    if (state.active !== path) state.selected = null;
    state.active = path;
    textarea.value = currentContents();
    render();
    if (state.view === "form") refreshOutline();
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
    if (state.view === "form") refreshOutline();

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

//
// Form view
//

async function postJSON(url, body) {
    const response = await fetch(url, { method: "POST", headers: WRITE_HEADERS, body: JSON.stringify(body) });
    return { ok: response.ok, body: await readJSON(response) };
}

async function loadSchema() {
    if (state.schema) return state.schema;
    const response = await fetch(`${API}/schema`, { cache: "no-store" });
    const body = await readJSON(response);
    if (!response.ok) throw new Error(describeError(body));
    state.schema = Object.fromEntries(body.widgets.map(w => [w.type, w.fields]));
    return state.schema;
}

function setView(view) {
    state.view = view;
    viewButtons.forEach(b => b.setAttribute("aria-pressed", String(b.dataset.view === view)));
    formView.hidden = view !== "form";
    yamlView.hidden = view !== "yaml";
    if (view === "form") refreshOutline();
    else textarea.value = currentContents();
}

async function refreshOutline() {
    if (state.active === null) return;

    try {
        await loadSchema();
    } catch (e) {
        setStatus("error", e.message);
        return;
    }

    const result = await postJSON(`${API}/outline`, { contents: currentContents() });
    if (!result.ok) {
        outlineEl.replaceChildren();
        formEl.replaceChildren(el("p", "color-subdue", "This file can't be shown as a form until its YAML is fixed: " + describeError(result.body)));
        return;
    }

    state.outline = result.body.entries;
    renderOutline();

    const selected = state.outline.find(e => JSON.stringify(e.path) === state.selected);
    if (selected) renderForm(selected);
    else formEl.replaceChildren(el("p", "color-subdue", state.outline.length ? "Pick a widget to edit." : "No widgets in this file."));
}

function el(tag, className, text) {
    const e = document.createElement(tag);
    if (className) e.className = className;
    if (text !== undefined) e.textContent = text;
    return e;
}

function renderOutline() {
    const groups = new Map();
    for (const entry of state.outline) {
        const key = entry.context.join(" / ") || state.active;
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(entry);
    }

    outlineEl.replaceChildren(...[...groups].map(([label, entries]) => {
        const group = el("div", "editor-outline-group");
        group.append(el("div", "editor-outline-label size-h6 color-subdue", label));
        for (const entry of entries) {
            const button = el("button", "editor-outline-item");
            button.type = "button";
            if (entry.include) {
                button.textContent = "Included: " + entry.include;
                button.addEventListener("click", () => openInclude(entry.include));
            } else {
                const title = entry.values?.title;
                button.textContent = title ? `${title} (${entry.type})` : entry.type;
                button.setAttribute("aria-current", String(JSON.stringify(entry.path) === state.selected));
                button.addEventListener("click", () => {
                    state.selected = JSON.stringify(entry.path);
                    renderOutline();
                    renderForm(entry);
                });
            }
            group.append(button);
        }
        return group;
    }));
}

function openInclude(includePath) {
    const normalized = includePath.replace(/^\.\//, "");
    const file = state.files.find(f => f.path === normalized || f.path.endsWith("/" + normalized) || normalized.endsWith(f.path));
    if (file && file.editable) selectFile(file.path);
    else setStatus("info", `${includePath} isn't editable here.`);
}

// Builds inputs for a list of field definitions. Returns the element and a
// read function that gives back the current values, omitting empty ones.
function buildFields(fields, values, yamlValues, depth) {
    const container = el("div", "editor-fields");
    const readers = [];

    for (const field of fields) {
        if (field.kind === "widgets") continue;

        const row = el("div", "editor-field");
        const id = "f-" + Math.random().toString(36).slice(2);
        const label = el("label", "editor-field-label", field.key);
        label.htmlFor = id;
        row.append(label);

        const value = values?.[field.key];
        const input = buildInput(field, value, yamlValues?.[field.key], id, depth);
        row.append(input.element);
        container.append(row);
        readers.push([field, input.read]);
    }

    return {
        element: container,
        read() {
            const out = {};
            for (const [field, read] of readers) {
                const v = read();
                if (v !== undefined) out[field.key] = v;
            }
            return out;
        },
        readers,
    };
}

function buildInput(field, value, yamlText, id, depth) {
    const isScalar = v => v === undefined || v === null || ["string", "number", "boolean"].includes(typeof v);

    // values that don't match the expected shape (e.g. ${VAR} in a bool) are edited as text
    if (field.kind === "bool" && (value === undefined || typeof value === "boolean")) {
        const select = el("select", "editor-input");
        select.id = id;
        for (const [v, text] of [["", "default"], ["true", "true"], ["false", "false"]]) {
            const option = el("option", "", text);
            option.value = v;
            select.append(option);
        }
        select.value = value === undefined ? "" : String(value);
        return { element: select, read: () => select.value === "" ? undefined : select.value === "true" };
    }

    if (field.kind === "strings" && (value === undefined || Array.isArray(value) && value.every(v => typeof v !== "object"))) {
        const area = el("textarea", "editor-input editor-input-multiline");
        area.id = id;
        area.rows = Math.max(2, (value?.length ?? 0) + 1);
        area.placeholder = "One per line";
        area.value = (value ?? []).join("\n");
        return {
            element: area,
            read: () => {
                const items = area.value.split("\n").map(s => s.trim()).filter(Boolean);
                return items.length ? items : undefined;
            },
        };
    }

    if (field.kind === "list" && depth < 3 && (value === undefined || Array.isArray(value) && value.every(v => v && typeof v === "object" && !Array.isArray(v)))) {
        return buildListInput(field, value ?? [], depth);
    }

    if (field.kind === "object" && depth < 3 && (value === undefined || value && typeof value === "object" && !Array.isArray(value))) {
        const nested = buildFields(field.fields, value ?? {}, null, depth + 1);
        nested.element.classList.add("editor-nested");
        return { element: nested.element, read: () => {
            const v = nested.read();
            return Object.keys(v).length ? v : undefined;
        }};
    }

    if (!isScalar(value) || ["yaml", "list", "object"].includes(field.kind)) {
        const area = el("textarea", "editor-input editor-input-multiline editor-input-code");
        area.id = id;
        area.value = yamlText ?? (isScalar(value) && value !== undefined && value !== null ? String(value) : "");
        area.rows = Math.min(12, Math.max(2, area.value.split("\n").length + 1));
        area.placeholder = "YAML";
        return { element: area, read: () => area.value.trim() === "" ? undefined : { $yaml: area.value } };
    }

    const multiline = field.kind === "text" || (typeof value === "string" && value.includes("\n"));
    const input = el(multiline ? "textarea" : "input", "editor-input" + (multiline ? " editor-input-multiline editor-input-code" : ""));
    input.id = id;
    if (multiline) input.rows = Math.min(16, Math.max(3, String(value ?? "").split("\n").length + 1));
    input.value = value === undefined || value === null ? "" : String(value);
    input.placeholder = { duration: "e.g. 30m, 1h", color: "e.g. 10 70 50 (hue saturation lightness)" }[field.kind] ?? "";

    if (field.options?.length) {
        const list = el("datalist");
        list.id = id + "-options";
        for (const option of field.options) {
            const o = el("option");
            o.value = option;
            list.append(o);
        }
        input.setAttribute("list", list.id);
        const wrapper = el("div");
        wrapper.append(input, list);
        return { element: wrapper, read: () => readScalar(field, input.value) };
    }

    return { element: input, read: () => readScalar(field, input.value) };
}

function readScalar(field, raw) {
    if (raw === "") return undefined;
    if (field.kind === "number" && /^-?\d+(\.\d+)?$/.test(raw.trim())) return Number(raw);
    return raw;
}

function buildListInput(field, items, depth) {
    const container = el("div", "editor-list");
    const rows = [];

    const addRow = (item) => {
        const row = el("div", "editor-list-item editor-nested");
        const nested = buildFields(field.fields, item, null, depth + 1);
        const remove = el("button", "editor-button editor-button-small", "Remove");
        remove.type = "button";
        const entry = { row, nested };
        remove.addEventListener("click", () => {
            rows.splice(rows.indexOf(entry), 1);
            row.remove();
        });
        row.append(nested.element, remove);
        rows.push(entry);
        container.insertBefore(row, addButton);
    };

    const addButton = el("button", "editor-button editor-button-small", "Add " + field.key.replace(/s$/, ""));
    addButton.type = "button";
    addButton.addEventListener("click", () => addRow({}));
    container.append(addButton);
    items.forEach(addRow);

    return {
        element: container,
        read: () => {
            const values = rows.map(r => r.nested.read()).filter(v => Object.keys(v).length);
            return values.length ? values : undefined;
        },
    };
}

function renderForm(entry) {
    const fields = state.schema?.[entry.type];
    if (!fields) {
        formEl.replaceChildren(el("p", "color-subdue", `No form for widget type "${entry.type}", edit it as YAML.`));
        return;
    }

    const heading = el("div", "editor-form-heading");
    heading.append(el("h2", "size-h3 color-highlight", entry.type), el("div", "size-h6 color-subdue", entry.context.join(" / ") + ` (line ${entry.line})`));

    const form = buildFields(fields, entry.values, entry.yaml, 0);
    const known = new Set(fields.map(f => f.key));
    const unknown = (entry.keys ?? []).filter(k => k !== "type" && !known.has(k));

    const apply = el("button", "editor-button editor-button-primary", "Apply to file");
    apply.type = "button";
    apply.addEventListener("click", () => applyForm(entry, fields, form));

    const footer = el("div", "editor-form-footer flex items-center gap-15 flex-wrap");
    footer.append(apply);
    if (unknown.length) footer.append(el("span", "color-subdue", "Kept as is, edit in YAML: " + unknown.join(", ")));

    formEl.replaceChildren(heading, form.element, footer);
}

async function applyForm(entry, fields, form) {
    const current = form.read();
    const changes = [];

    for (const field of fields) {
        if (field.kind === "widgets") continue;
        const next = current[field.key];
        const isYAML = next && typeof next === "object" && "$yaml" in next;
        const previous = isYAML ? entry.yaml?.[field.key] ?? entry.values?.[field.key] : entry.values?.[field.key];
        const nextComparable = isYAML ? next.$yaml : next;

        if (JSON.stringify(nextComparable) === JSON.stringify(previous)) continue;
        if (isYAML && typeof previous === "string" && previous.trim() === next.$yaml.trim()) continue;
        if (next === undefined && !(entry.keys ?? []).includes(field.key)) continue;

        changes.push({ key: field.key, value: next ?? null });
    }

    if (changes.length === 0) {
        setStatus("info", "No changes to apply.");
        return;
    }

    const result = await postJSON(`${API}/edit-widget`, { contents: currentContents(), path: entry.path, changes });
    if (!result.ok) {
        setStatus("error", describeError(result.body));
        return;
    }

    state.edits.set(state.active, result.body.contents);
    textarea.value = result.body.contents;
    setStatus("info", `Applied ${changes.length} change(s) to ${state.active}. Validate or save when ready.`);
    render();
    refreshOutline();
}

viewButtons.forEach(b => b.addEventListener("click", () => setView(b.dataset.view)));

validateButton.addEventListener("click", validate);
saveButton.addEventListener("click", save);

load();
