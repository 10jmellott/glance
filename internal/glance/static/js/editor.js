import { icon } from "./editor-icons.js";

const API = pageData.baseURL + "/api/editor";
const WRITE_HEADERS = { "Content-Type": "application/json", "X-Glance-Editor": "1" };

// Display labels and icons only. Which widget types exist, and every field
// they have, comes from Glance itself through /api/editor/schema; types not
// listed here still work and fall back to their type name and a generic icon.
const WIDGET_DISPLAY = {
    "rss": ["RSS", "rss"],
    "bookmarks": ["Bookmarks", "bookmark"],
    "html": ["HTML", "code-xml"],
    "weather": ["Weather", "cloud"],
    "clock": ["Clock", "clock"],
    "monitor": ["Monitor", "activity"],
    "search": ["Search", "search"],
    "videos": ["Videos", "play"],
    "hacker-news": ["Hacker News", "flame"],
    "lobsters": ["Lobsters", "globe"],
    "reddit": ["Reddit", "radio"],
    "markets": ["Markets", "trending-up"],
    "to-do": ["To-do", "list-todo"],
    "calendar": ["Calendar", "calendar"],
    "releases": ["Releases", "package"],
    "repository": ["Repository", "git-branch"],
    "server-stats": ["Server Stats", "server"],
    "docker-containers": ["Docker Containers", "container"],
    "dns-stats": ["DNS Stats", "wifi"],
    "change-detection": ["Change Detection", "eye"],
    "twitch-channels": ["Twitch Channels", "tv"],
    "twitch-top-games": ["Twitch Top Games", "gamepad-2"],
    "iframe": ["iFrame", "globe"],
    "extension": ["Extension", "puzzle"],
    "custom-api": ["Custom API", "code-xml"],
    "group": ["Group", "layers"],
    "split-column": ["Split Column", "columns-2"],
    "calendar-legacy": ["Calendar (legacy)", "calendar"],
};
const WIDGET_ORDER = Object.keys(WIDGET_DISPLAY);
const widgetLabel = type => WIDGET_DISPLAY[type]?.[0] ?? humanize(type || "widget");
const widgetIcon = type => WIDGET_DISPLAY[type]?.[1] ?? "puzzle";
const SECTION_LABELS = { auth: "Authentication" };
const FIELD_HINTS = {
    "background-color": "HSL, e.g. 240 8 9",
    "primary-color": "HSL, e.g. 43 50 70",
    "positive-color": "HSL",
    "negative-color": "HSL",
    "cache": "e.g. 30m, 1h, 6h",
    "secret-key": "Generate with: glance secret:make",
    "users": "Prefer password-hash, generated with: glance password:hash",
};

const state = {
    files: [],        // as returned by the API
    edits: new Map(), // path -> edited contents
    active: null,     // path of the file being edited
    model: null,
    modelError: null,
    schema: null,
    variables: null,
    pageIndex: 0,
    selected: null,   // JSON of the selected widget's path
    queue: Promise.resolve(),
    busy: false,      // saving or reloading: edits are locked
    loading: 0,       // bumped on each file open, so stale model responses are dropped
};

const $ = id => document.getElementById(id);
const sidebar = $("sidebar");
const canvas = $("canvas");
const settings = $("settings");
const fileSelect = $("file-select");
const saveButton = $("save-button");
const validateButton = $("validate-button");
const revertButton = $("revert-button");
const yamlButton = $("yaml-button");
const dirtyIndicator = $("dirty-indicator");
const toastEl = $("toast");
const modalRoot = $("modal-root");

//
// DOM helpers
//

function h(tag, props = {}, ...children) {
    const el = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
        if (value === undefined || value === null || value === false) continue;
        if (key === "class") el.className = value;
        else if (key === "text") el.textContent = value;
        else if (key === "icon") el.innerHTML = icon(value, props.iconSize ?? 14);
        else if (key === "iconSize") continue;
        else if (key.startsWith("on")) el.addEventListener(key.slice(2).toLowerCase(), value);
        else if (key === "value" || key === "selected" || key === "disabled") el[key] = value;
        else el.setAttribute(key, value === true ? "" : value);
    }
    for (const child of children.flat()) {
        if (child === null || child === undefined || child === false) continue;
        el.append(child instanceof Node ? child : document.createTextNode(String(child)));
    }
    return el;
}

function iconButton(iconName, title, onClick, { disabled = false, cls = "icon-btn", size = 13 } = {}) {
    return h("button", {
        type: "button", class: cls, title, "aria-label": title, disabled, icon: iconName, iconSize: size,
        onClick: e => { e.stopPropagation(); onClick(e); },
    });
}

function humanize(key) {
    const text = key.replace(/-/g, " ");
    return (text.charAt(0).toUpperCase() + text.slice(1))
        .replace(/\burl\b/gi, "URL").replace(/\bcss\b/gi, "CSS").replace(/\bapi\b/gi, "API").replace(/\bhtml\b/gi, "HTML");
}

function singular(key) {
    return humanize(key).replace(/ies$/, "y").replace(/s$/, "");
}

let toastTimer;
function toast(kind, message, sticky = false) {
    clearTimeout(toastTimer);
    toastEl.dataset.kind = kind;
    toastEl.textContent = message;
    toastEl.hidden = false;
    if (!sticky) toastTimer = setTimeout(() => (toastEl.hidden = true), kind === "error" ? 9000 : 3500);
}
toastEl.addEventListener("click", () => (toastEl.hidden = true));

document.querySelectorAll("[data-icon]").forEach(el => {
    el.innerHTML = icon(el.dataset.icon, Number(el.dataset.iconSize ?? 14));
});

//
// API
//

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

async function api(method, path, body) {
    const options = { method, cache: "no-store" };
    if (method !== "GET") options.headers = WRITE_HEADERS;
    if (body !== undefined) options.body = JSON.stringify(body);
    try {
        const response = await fetch(API + path, options);
        return { ok: response.ok, status: response.status, body: await readJSON(response) };
    } catch (e) {
        return { ok: false, status: 0, body: { error: "Request failed: " + e.message } };
    }
}

//
// File state
//

function activeFile() {
    return state.files.find(f => f.path === state.active);
}

function currentContents() {
    const file = activeFile();
    if (!file) return "";
    return state.edits.has(file.path) ? state.edits.get(file.path) : file.contents;
}

function changedFiles() {
    return state.files
        .filter(f => state.edits.has(f.path) && state.edits.get(f.path) !== f.contents)
        .map(f => ({ path: f.path, contents: state.edits.get(f.path), hash: f.hash }));
}

function renderChrome() {
    const dirty = changedFiles();
    dirtyIndicator.hidden = dirty.length === 0;
    dirtyIndicator.textContent = dirty.length > 1 ? `Unsaved changes in ${dirty.length} files` : "Unsaved changes";
    revertButton.hidden = dirty.length === 0;
    saveButton.disabled = state.busy || dirty.length === 0;
    validateButton.disabled = state.busy;
    revertButton.disabled = state.busy;
    yamlButton.disabled = state.busy || !state.model && !state.modelError;
    fileSelect.disabled = state.busy;
    document.body.classList.toggle("is-busy", state.busy);

    fileSelect.hidden = state.files.length < 2;
    fileSelect.replaceChildren(...state.files.map(f => {
        const isDirty = dirty.some(d => d.path === f.path);
        return h("option", {
            value: f.path,
            disabled: !f.editable,
            selected: f.path === state.active,
            text: (isDirty ? "● " : "") + f.path + (f.editable ? "" : " (read-only)"),
        });
    }));
}

async function loadFiles({ keepActive = false } = {}) {
    const result = await api("GET", "/config");
    if (!result.ok) {
        toast("error", describeError(result.body), true);
        return;
    }

    const previous = state.active;
    state.files = result.body.files;
    state.edits.clear();

    const keep = keepActive && state.files.some(f => f.path === previous && f.editable);
    await openFile(keep ? previous : state.files.find(f => f.main)?.path, { keepSelection: keep, force: true });
}

function contentsOf(path) {
    const file = state.files.find(f => f.path === path);
    if (!file) return null;
    return state.edits.has(path) ? state.edits.get(path) : file.contents;
}

async function openFile(path, { keepSelection = false, force = false } = {}) {
    const file = state.files.find(f => f.path === path);
    if (!file || !file.editable || (state.busy && !force)) return;

    if (!keepSelection) {
        state.pageIndex = 0;
        state.selected = null;
    }
    // clear the old model right away so nothing can be edited against it
    // while the new one loads
    state.active = path;
    state.model = null;
    state.modelError = null;
    const token = ++state.loading;
    renderAll();

    // wait for edits queued on the previous file before reading this one
    await state.queue;
    if (token !== state.loading) return;
    const result = await api("POST", "/model", { contents: contentsOf(path) });
    if (token !== state.loading || state.active !== path) return;
    state.model = result.ok ? result.body.model : null;
    state.modelError = result.ok ? null : describeError(result.body);
    renderAll();
}

function openInclude(includePath) {
    const clean = includePath.trim().replace(/^\.\//, "");
    const file = state.files.find(f => f.path === clean || f.path.endsWith("/" + clean) || clean.endsWith("/" + f.path));
    if (file && file.editable) {
        openFile(file.path);
    } else {
        toast("info", `${includePath} can't be edited here.`);
    }
}

// Runs edit operations on the active file one at a time, each against the
// result of the previous one
function apply(ops, { rerenderSettings = true, after } = {}) {
    if (state.busy || !state.model) {
        toast("info", state.busy ? "Wait for the save to finish before editing." : "Wait for the file to load before editing.");
        renderAll();
        return Promise.resolve(false);
    }

    // bind the edit to the file it was made in, even if another file is
    // opened before the request runs
    const path = state.active;
    const token = state.loading;
    state.queue = state.queue.then(async () => {
        const contents = contentsOf(path);
        if (contents === null) return false;
        const result = await api("POST", "/apply", { contents, ops });
        if (!result.ok) {
            toast("error", describeError(result.body));
            if (state.active === path) renderAll();
            return false;
        }

        state.edits.set(path, result.body.contents);
        if (state.active !== path || token !== state.loading) {
            renderChrome();
            return true;
        }
        state.model = result.body.model;
        state.modelError = null;
        if (after) after();
        renderSidebar();
        renderCanvas();
        if (rerenderSettings) renderSettings();
        renderChrome();
        return true;
    });
    return state.queue;
}

//
// Model lookups
//

function pages() {
    return state.model?.pages ?? [];
}

function activePage() {
    const list = pages();
    if (state.pageIndex >= list.length) state.pageIndex = Math.max(0, list.length - 1);
    return list[state.pageIndex];
}

function allWidgetLists() {
    const lists = [];
    const visit = (widgets, path) => {
        lists.push({ widgets, path });
        for (const w of widgets) if (w.childrenPath) visit(w.children ?? [], w.childrenPath);
    };
    if (state.model?.kind === "widgets") visit(state.model.widgets, state.model.widgetsPath);
    for (const page of pages()) {
        for (const column of page.columns) visit(column.widgets, column.widgetsPath);
        if (page.headWidgets) visit(page.headWidgets, page.headWidgetsPath);
    }
    return lists;
}

function findSelectedWidget() {
    if (!state.selected) return null;
    for (const { widgets } of allWidgetLists()) {
        const found = widgets.find(w => JSON.stringify(w.path) === state.selected);
        if (found) return found;
    }
    return null;
}

function select(widget) {
    state.selected = widget ? JSON.stringify(widget.path) : null;
    renderCanvas();
    renderSettings();
}

//
// Sidebar
//

function renderSidebar() {
    const kind = state.model?.kind;
    const list = pages();

    if (kind !== "config" && kind !== "page") {
        sidebar.replaceChildren(
            h("div", { class: "section-label sidebar__section-label", text: "File" }),
            h("div", { class: "sidebar__note", text: kind === "widgets" ? `${state.active} is a list of widgets included from another file.` : `${state.active ?? ""}` }),
        );
        return;
    }

    const isConfig = kind === "config";
    const items = list.map((page, i) => {
        const name = page.include ? `Included: ${page.include}` : String(page.values?.name ?? `Page ${i + 1}`);
        const item = h("div", {
            class: "sidebar__page-item" + (i === state.pageIndex ? " sidebar__page-item--active" : ""),
            role: "button",
            tabindex: "0",
            "aria-current": i === state.pageIndex ? "page" : null,
            title: page.include ? null : "Double-click to rename",
            onClick: () => {
                if (page.include) return openInclude(page.include);
                if (i === state.pageIndex && !state.selected) return;
                state.pageIndex = i;
                state.selected = null;
                renderAll();
            },
            onKeydown: e => { if (e.key === "Enter" && e.target === item) item.click(); },
            onDblclick: e => { e.preventDefault(); if (!page.include) startRename(item, page); },
        },
            h("span", { class: "sidebar__page-name", text: name }),
            isConfig ? h("div", { class: "sidebar__page-actions" },
                iconButton("chevron-up", "Move up", () => movePage(i, i - 1), { disabled: i === 0, cls: "icon-btn sidebar__page-btn", size: 11 }),
                iconButton("chevron-down", "Move down", () => movePage(i, i + 1), { disabled: i === list.length - 1, cls: "icon-btn sidebar__page-btn", size: 11 }),
                page.include ? null : iconButton("copy", "Duplicate page", () => duplicatePage(i, page), { cls: "icon-btn sidebar__page-btn action-btn--duplicate", size: 11 }),
                list.length > 1 ? iconButton("trash-2", "Delete page", () => deletePage(i, name), { cls: "icon-btn sidebar__page-btn action-btn--delete", size: 11 }) : null,
            ) : null,
        );
        return item;
    });

    sidebar.replaceChildren(
        h("div", { class: "section-label sidebar__section-label", text: "Pages" }),
        h("nav", { class: "sidebar__list" }, items),
        isConfig ? h("div", { class: "sidebar__footer" },
            h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: addPage }, h("span", { icon: "plus" }), "Add page"),
        ) : null,
    );
}

function startRename(item, page) {
    const nameEl = item.querySelector(".sidebar__page-name");
    const actions = item.querySelector(".sidebar__page-actions");
    const input = h("input", { class: "sidebar__rename-input", value: String(page.values?.name ?? ""), "aria-label": "Page name" });
    let done = false;
    const finish = commit => {
        if (done) return;
        done = true;
        const value = input.value.trim();
        if (commit && value && value !== page.values?.name) {
            apply([{ op: "set", path: page.path, changes: [{ key: "name", value }] }]);
        } else {
            renderSidebar();
        }
    };
    input.addEventListener("click", e => e.stopPropagation());
    input.addEventListener("dblclick", e => e.stopPropagation());
    input.addEventListener("blur", () => finish(true));
    input.addEventListener("keydown", e => {
        e.stopPropagation();
        if (e.key === "Enter") finish(true);
        if (e.key === "Escape") finish(false);
    });
    nameEl.replaceWith(input);
    actions?.remove();
    input.focus();
    input.select();
}

function addPage() {
    const count = pages().length;
    apply([{ op: "insert", path: ["pages"], value: { name: `Page ${count + 1}`, columns: [{ size: "full", widgets: [] }] } }], {
        after: () => { state.pageIndex = count; state.selected = null; },
    });
}

function movePage(from, to) {
    apply([{ op: "move", path: ["pages", from], to: ["pages"], index: to }], {
        after: () => {
            if (state.pageIndex === from) state.pageIndex = to;
            else if (state.pageIndex === to) state.pageIndex = from;
        },
    });
}

function duplicatePage(index, page) {
    const changes = [{ key: "name", value: `${page.values?.name ?? "Page"} (copy)` }];
    if (page.keys?.includes("slug")) changes.push({ key: "slug", value: null });
    apply([
        { op: "duplicate", path: ["pages", index] },
        { op: "set", path: ["pages", index + 1], changes },
    ], { after: () => { state.pageIndex = index + 1; state.selected = null; } });
}

function deletePage(index, name) {
    if (!confirm(`Delete the page "${name}"?`)) return;
    apply([{ op: "remove", path: ["pages", index] }], {
        after: () => {
            if (state.pageIndex > index || state.pageIndex >= pages().length) state.pageIndex = Math.max(0, state.pageIndex - 1);
            state.selected = null;
        },
    });
}

//
// Canvas
//

function canvasMessage(text, detail, action) {
    canvas.replaceChildren(h("div", { class: "canvas__message" },
        h("p", { text }),
        detail ? h("p", { class: "panel-hint", text: detail }) : null,
        action ?? null,
    ));
}

function renderCanvas() {
    if (!state.model) {
        if (state.modelError) {
            canvasMessage("This file can't be shown until its YAML is fixed.", state.modelError,
                h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: openYamlModal, text: "Edit YAML" }));
        } else {
            canvasMessage("Loading…");
        }
        return;
    }

    if (state.model.kind === "widgets") {
        canvas.replaceChildren(h("div", { class: "canvas__inner" },
            h("div", { class: "canvas__columns" },
                renderColumn({ size: "full", widgets: state.model.widgets, widgetsPath: state.model.widgetsPath, label: "Widgets" }, null, 0, 1),
            ),
        ));
        return;
    }

    const page = activePage();
    if (!page || state.model.kind === "other") {
        canvasMessage("This file doesn't contain pages or widgets the visual editor understands.", null,
            h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: openYamlModal, text: "Edit YAML" }));
        return;
    }

    if (page.include) {
        canvasMessage(`This page is included from ${page.include}.`, null,
            h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: () => openInclude(page.include), text: "Open file" }));
        return;
    }

    const columns = page.columns;
    const maxColumns = page.values?.width === "slim" ? 2 : 3;

    canvas.replaceChildren(h("div", { class: "canvas__inner", onClick: e => { if (e.target === e.currentTarget) select(null); } },
        page.headWidgets?.length ? h("div", { class: "canvas__head" },
            renderColumn({ size: "full", widgets: page.headWidgets, widgetsPath: page.headWidgetsPath, label: "Head widgets" }, null, 0, 1),
        ) : null,
        h("div", { class: "canvas__columns" },
            columns.map((column, i) => renderColumn(column, page, i, columns.length)),
            columns.length < maxColumns ? h("button", {
                type: "button", class: "add-column-btn", title: "Add column", "aria-label": "Add column", icon: "plus",
                onClick: () => apply([{ op: "insert", path: page.columnsPath, value: { size: "small", widgets: [] } }]),
            }) : null,
        ),
    ));
}

function renderColumn(column, page, index, count) {
    const fullCount = page ? page.columns.filter(c => c.size === "full").length : 0;
    const canShrink = column.size === "full" && fullCount > 1;
    const canGrow = column.size !== "full" && fullCount < 2;
    const label = column.label ?? (column.size === "full" ? "Full" : column.size === "small" ? "Small" : "Column");

    const header = h("div", { class: "canvas__column-header" },
        h("span", { class: "section-label", text: label }),
        page ? h("div", { class: "canvas__column-actions" },
            iconButton(column.size === "full" ? "minimize-2" : "maximize-2", column.size === "full" ? "Switch to small" : "Switch to full",
                () => apply([{ op: "set", path: column.path, changes: [{ key: "size", value: column.size === "full" ? "small" : "full" }] }]),
                { disabled: column.size === "full" ? !canShrink : !canGrow }),
            iconButton("x", "Remove column", () => {
                if (column.widgets.length && !confirm(`Remove this column and its ${column.widgets.length} widget(s)?`)) return;
                apply([{ op: "remove", path: column.path }], { after: () => (state.selected = null) });
            }, { disabled: count <= 1 }),
        ) : null,
    );

    const siblings = page ? page.columns : null;
    return h("div", { class: `canvas__column canvas__column--${column.size === "small" ? "small" : "full"}` },
        header,
        h("div", { class: "canvas__widgets" },
            column.widgets.map((widget, i) => renderWidgetCard(widget, column.widgets, column.widgetsPath, i, siblings ? {
                left: index > 0 ? siblings[index - 1].widgetsPath : null,
                right: index < siblings.length - 1 ? siblings[index + 1].widgetsPath : null,
            } : {})),
            h("button", { type: "button", class: "add-widget-btn", onClick: () => openWidgetPicker(column.widgetsPath) },
                h("span", { icon: "plus", iconSize: 13 }), "Add widget"),
        ),
    );
}

function renderWidgetCard(widget, siblings, listPath, index, neighbours = {}) {
    const moveTo = (targetPath, targetIndex) => apply([{ op: "move", path: widget.path, to: targetPath, index: targetIndex }], {
        after: () => (state.selected = null),
    });

    const actions = h("div", { class: "widget-card__actions" },
        "left" in neighbours ? iconButton("chevron-left", "Move to left column", () => moveTo(neighbours.left), { disabled: !neighbours.left, cls: "action-btn" }) : null,
        iconButton("chevron-up", "Move up", () => moveTo(listPath, index - 1), { disabled: index === 0, cls: "action-btn" }),
        iconButton("chevron-down", "Move down", () => moveTo(listPath, index + 1), { disabled: index === siblings.length - 1, cls: "action-btn" }),
        "right" in neighbours ? iconButton("chevron-right", "Move to right column", () => moveTo(neighbours.right), { disabled: !neighbours.right, cls: "action-btn" }) : null,
        h("div", { class: "widget-card__actions-spacer" }),
        widget.include ? null : iconButton("copy", "Duplicate", () => apply([{ op: "duplicate", path: widget.path }]), { cls: "action-btn action-btn--duplicate" }),
        iconButton("trash-2", "Delete", () => {
            const label = widget.include ? `the include of ${widget.include}` : `this ${widget.type} widget`;
            if (!confirm(`Delete ${label}?`)) return;
            apply([{ op: "remove", path: widget.path }], { after: () => (state.selected = null) });
        }, { cls: "action-btn action-btn--delete" }),
    );

    if (widget.include) {
        return h("div", { class: "widget-card widget-card--include" },
            h("div", { class: "widget-card__header" },
                h("span", { class: "widget-card__icon", icon: "file-code" }),
                h("span", { class: "type-chip type-chip--include", text: "include" }),
                h("span", { class: "widget-card__title", text: widget.include }),
                h("div", { class: "widget-card__actions-spacer" }),
                h("button", { type: "button", class: "app-btn app-btn--ghost", style: "height: 24px", onClick: () => openInclude(widget.include), text: "Open" }),
            ),
            actions,
        );
    }

    const selected = JSON.stringify(widget.path) === state.selected;
    const title = widget.values?.title;
    const card = h("div", {
        class: "widget-card" + (selected ? " widget-card--selected" : ""),
        tabindex: "0",
        role: "button",
        "aria-pressed": String(selected),
        "aria-label": `${widget.type} widget${title ? ": " + title : ""}`,
        onClick: e => { e.stopPropagation(); select(widget); },
        onKeydown: e => { if (e.key === "Enter" && e.target === card) select(widget); },
    },
        h("div", { class: "widget-card__header" },
            h("span", { class: "widget-card__icon", icon: widgetIcon(widget.type) }),
            h("span", { class: "type-chip", text: widget.type || "unknown" }),
            title ? h("span", { class: "widget-card__title", text: String(title) }) : null,
        ),
        widget.childrenPath ? h("div", { class: "widget-card__children", onClick: e => e.stopPropagation() },
            (widget.children ?? []).map((child, i) => renderWidgetCard(child, widget.children, widget.childrenPath, i)),
            h("button", { type: "button", class: "add-widget-btn add-widget-btn--small", onClick: () => openWidgetPicker(widget.childrenPath, {
                // Glance rejects groups and split columns inside a group
                exclude: widget.type === "group" ? ["group", "split-column"] : [],
            }) },
                h("span", { icon: "plus", iconSize: 12 }), "Add widget"),
        ) : null,
        actions,
    );

    return card;
}

//
// Modals
//

function openModal(panel) {
    const previousFocus = document.activeElement;
    const overlay = h("div", { class: "modal-overlay" }, panel);
    const onKey = e => { if (e.key === "Escape") { e.stopPropagation(); close(); } };
    const close = () => {
        overlay.remove();
        document.removeEventListener("keydown", onKey, true);
        previousFocus?.focus?.();
    };
    overlay.addEventListener("mousedown", e => { if (e.target === overlay) close(); });
    document.addEventListener("keydown", onKey, true);
    modalRoot.replaceChildren(overlay);
    return close;
}

// Widget types from Glance's registry, in the old editor's order, with any
// type it didn't know about after them
function pickerTypes(exclude) {
    const rank = type => (WIDGET_ORDER.includes(type) ? WIDGET_ORDER.indexOf(type) : WIDGET_ORDER.length);
    return (state.schema?.widgets ?? [])
        .map(w => w.type)
        .filter(type => !exclude.includes(type))
        .sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

function openWidgetPicker(listPath, { exclude = [] } = {}) {
    let close;
    const panel = h("div", { class: "modal-panel", role: "dialog", "aria-modal": "true", "aria-label": "Add widget" },
        h("div", { class: "modal-panel__header" },
            h("span", { class: "modal-panel__title", text: "Add Widget" }),
            iconButton("x", "Close", () => close(), { size: 16 }),
        ),
        h("div", { class: "picker-grid" }, pickerTypes(exclude).map(type =>
            h("button", {
                type: "button", class: "picker-item",
                onClick: () => {
                    close();
                    const list = allWidgetLists().find(l => JSON.stringify(l.path) === JSON.stringify(listPath));
                    const newIndex = list ? list.widgets.length : 0;
                    apply([{ op: "insert", path: listPath, value: { type } }], {
                        after: () => (state.selected = JSON.stringify([...listPath, newIndex])),
                    });
                },
            }, h("span", { icon: widgetIcon(type), iconSize: 16 }), h("span", { text: widgetLabel(type) })),
        )),
    );
    close = openModal(panel);
    panel.querySelector(".picker-item")?.focus();
}

function openYamlModal() {
    const original = currentContents();
    const textarea = h("textarea", { class: "yaml-editor", spellcheck: "false", "aria-label": `${state.active} contents` });
    textarea.value = original;
    textarea.addEventListener("keydown", e => {
        if (e.key === "Tab" && !e.shiftKey) {
            e.preventDefault();
            textarea.setRangeText("  ", textarea.selectionStart, textarea.selectionEnd, "end");
        }
    });

    let close;
    const path = state.active;
    const applyText = async () => {
        close();
        if (textarea.value === original || state.busy) return;
        await state.queue;
        state.edits.set(path, textarea.value);
        if (state.active === path) await openFile(path, { keepSelection: true });
        else renderChrome();
    };

    const copyLabel = h("span", { text: "Copy" });
    const copyButton = h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: async () => {
        await navigator.clipboard.writeText(textarea.value);
        copyLabel.textContent = "Copied!";
        setTimeout(() => (copyLabel.textContent = "Copy"), 1500);
    } }, h("span", { icon: "clipboard", iconSize: 13 }), copyLabel);

    const panel = h("div", { class: "modal-panel modal-panel--wide", role: "dialog", "aria-modal": "true", "aria-label": "Edit YAML" },
        h("div", { class: "modal-panel__header" },
            h("span", { class: "modal-panel__title", text: state.active ?? "YAML" }),
            h("div", { class: "modal-panel__actions" },
                copyButton,
                h("button", { type: "button", class: "app-btn app-btn--ghost", onClick: () => download(state.active, textarea.value) },
                    h("span", { icon: "download", iconSize: 13 }), "Download"),
                h("button", { type: "button", class: "app-btn app-btn--primary", onClick: applyText, text: "Apply" }),
                iconButton("x", "Close without applying", () => close(), { size: 16 }),
            ),
        ),
        textarea,
    );
    close = openModal(panel);
    textarea.focus();
}

function download(path, contents) {
    const a = h("a", { href: URL.createObjectURL(new Blob([contents], { type: "text/yaml" })), download: (path ?? "glance.yml").split("/").pop() });
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

//
// Settings panel
//

function renderSettings() {
    const widget = findSelectedWidget();
    if (state.selected && !widget) state.selected = null;

    if (widget) {
        const schema = state.schema?.widgets.find(w => w.type === widget.type);
        const header = h("div", { class: "settings-panel__header" },
            h("span", { class: "settings-panel__title", text: widget.values?.title ? String(widget.values.title) : widgetLabel(widget.type) }),
            h("span", { class: "type-chip", text: widget.type }),
            iconButton("x", "Back to config (Esc)", () => select(null), { size: 14 }),
        );
        const body = h("div", { class: "settings-panel__body" });

        if (!schema) {
            body.append(h("p", { class: "panel-hint", text: `There's no form for widget type "${widget.type}". Use Edit YAML instead.` }));
        } else {
            const shared = schema.fields.filter(f => f.shared);
            const own = schema.fields.filter(f => !f.shared && f.kind !== "widgets");
            const isComplex = f => ["list", "object", "yaml"].includes(f.kind);

            body.append(section("General", shared.map(f => fieldControl(f, widget))));
            const simple = own.filter(f => !isComplex(f));
            if (simple.length) body.append(section(widgetLabel(widget.type), simple.map(f => fieldControl(f, widget))));
            for (const field of own.filter(isComplex)) body.append(section(humanize(field.key), [fieldControl(field, widget, { bare: true })]));

            const known = new Set(schema.fields.map(f => f.key).concat(["type", "widgets"]));
            const unknown = (widget.keys ?? []).filter(k => !known.has(k));
            if (unknown.length) {
                body.append(section("Other keys", [
                    h("p", { class: "panel-hint", text: "Keys this form doesn't know about. They're kept as they are." }),
                    ...unknown.map(key => fieldControl({ key, kind: "yaml" }, widget)),
                ]));
            }
        }

        settings.replaceChildren(header, body);
        return;
    }

    const header = h("div", { class: "settings-panel__header" }, h("span", { class: "settings-panel__title", text: "Config" }));
    const body = h("div", { class: "settings-panel__body" });
    const page = activePage();

    if (page && !page.include && state.schema) {
        body.append(section("Page", state.schema.page.map(f => fieldControl(f, page))));
    }

    if (state.model?.kind === "config" && state.schema) {
        for (const key of state.schema.sectionOrder ?? []) {
            const target = state.model.sections?.[key];
            const fields = state.schema.sections[key];
            if (!target || !fields) continue;
            const controls = fields.map(f => fieldControl(f, target));
            if (key === "editor") controls.unshift(h("p", { class: "panel-hint", text: "Turning the editor off takes effect after saving, and only editing the file directly turns it back on." }));
            body.append(section(SECTION_LABELS[key] ?? humanize(key), controls));
        }
        body.append(variablesSection());
    }

    if (!body.childElementCount) {
        body.append(h("p", { class: "panel-hint", text: "Select a widget to edit it." }));
    }

    settings.replaceChildren(header, body);
}

function section(label, children) {
    return h("section", { class: "panel-section" },
        h("div", { class: "panel-section__header" }, h("span", { class: "section-label", text: label })),
        h("div", { class: "panel-section__body" }, children),
    );
}

function setKey(target, key, value) {
    return apply([{ op: "set", path: target.path, changes: [{ key, value: value === undefined ? null : value }] }], { rerenderSettings: false });
}

function formRow(field, control) {
    if (control.isToggle) return control.element;
    return h("div", { class: "form-row" },
        h("label", { class: "form-row__label", for: control.id, text: humanize(field.key) }),
        control.element,
        FIELD_HINTS[field.key] ? h("p", { class: "form-row__hint", text: FIELD_HINTS[field.key] }) : null,
    );
}

// A control for one key of a mapping, applied as soon as it changes
function fieldControl(field, target, { bare = false } = {}) {
    const control = buildInput(field, target.values?.[field.key], target.yaml?.[field.key], next => setKey(target, field.key, next));
    return bare ? control.element : formRow(field, control);
}

let inputCounter = 0;

// Returns { element, id } and calls onChange with the new value, undefined
// meaning the key should be removed
function buildInput(field, value, yamlText, onChange) {
    const id = "field-" + ++inputCounter;
    const isScalar = v => v === undefined || v === null || ["string", "number", "boolean"].includes(typeof v);

    if (field.kind === "bool" && (value === undefined || value === null || typeof value === "boolean")) {
        const toggle = h("button", { type: "button", class: "toggle", role: "switch", id, "aria-checked": String(value === true) });
        const label = h("label", { class: "toggle-row", for: id }, h("span", { text: humanize(field.key) }), toggle);
        toggle.addEventListener("click", e => {
            e.preventDefault();
            const next = toggle.getAttribute("aria-checked") !== "true";
            toggle.setAttribute("aria-checked", String(next));
            // like the old editor, off removes the key, unless it was explicitly false
            onChange(next ? true : (value === false ? false : undefined));
        });
        return { element: label, id, isToggle: true };
    }

    if (field.kind === "strings" && (value === undefined || value === null || (Array.isArray(value) && value.every(v => !v || typeof v !== "object")))) {
        return stringListInput(id, value ?? [], field, onChange);
    }

    if (field.kind === "list" && (value === undefined || value === null || (Array.isArray(value) && value.every(v => v && typeof v === "object" && !Array.isArray(v))))) {
        return objectListInput(id, field, value ?? [], onChange);
    }

    if (field.kind === "map" && (value === undefined || value === null || (typeof value === "object" && !Array.isArray(value)))) {
        return mapInput(id, field, value, onChange);
    }

    if (field.kind === "object" && (value === undefined || value === null || (typeof value === "object" && !Array.isArray(value)))) {
        const current = { ...(value ?? {}) };
        const rows = field.fields.map(sub => formRow(sub, buildInput(sub, current[sub.key], null, next => {
            if (next === undefined) delete current[sub.key]; else current[sub.key] = next;
            onChange(Object.keys(current).length ? orderLike(current, field.fields) : undefined);
        })));
        return { element: h("div", { class: "item-card", id }, rows), id };
    }

    if (!isScalar(value) || ["yaml", "list", "object", "strings", "map"].includes(field.kind)) {
        const area = h("textarea", { class: "app-textarea app-textarea--code", id, spellcheck: "false", placeholder: "YAML" });
        // JSON is valid YAML and keeps a string like "true" from becoming a bool
        area.value = yamlText ?? (value === undefined || value === null ? "" : typeof value === "string" ? JSON.stringify(value) : String(value));
        area.rows = Math.min(14, Math.max(3, area.value.split("\n").length + 1));
        area.addEventListener("change", () => onChange(area.value.trim() === "" ? undefined : { $yaml: area.value }));
        return { element: area, id };
    }

    const stringValue = value === undefined || value === null ? "" : String(value);

    if (field.options?.length && !field.openOptions && (stringValue === "" || field.options.includes(stringValue))) {
        const selectEl = h("select", { class: "app-select", id },
            h("option", { value: "", text: "Default" }),
            field.options.map(o => h("option", { value: o, text: o, selected: o === stringValue })),
        );
        selectEl.addEventListener("change", () => onChange(selectEl.value || undefined));
        return { element: selectEl, id };
    }

    const multiline = field.kind === "text" || stringValue.includes("\n");
    const input = multiline
        ? h("textarea", { class: "app-textarea app-textarea--code", id, spellcheck: "false" })
        : h("input", { class: "app-input", id, type: "text", inputmode: field.kind === "number" ? "decimal" : null, autocomplete: "off" });
    input.value = stringValue;
    if (multiline) input.rows = Math.min(16, Math.max(4, stringValue.split("\n").length + 1));

    const placeholders = { duration: "e.g. 1h", color: "e.g. 240 8 9" };
    if (placeholders[field.kind]) input.placeholder = placeholders[field.kind];

    let element = input;
    if (field.options?.length) {
        const list = h("datalist", { id: id + "-options" }, field.options.map(o => h("option", { value: o })));
        input.setAttribute("list", list.id);
        element = h("div", {}, input, list);
    }

    input.addEventListener("change", () => onChange(readScalar(field, input.value)));
    return { element, id };
}

function readScalar(field, raw) {
    if (raw === "") return undefined;
    if (field.kind === "number" && /^-?\d+(\.\d+)?$/.test(raw.trim())) return Number(raw);
    return raw;
}

function orderLike(object, fields) {
    const order = fields.map(f => f.key);
    return Object.fromEntries(Object.entries(object).sort(([a], [b]) => {
        const ia = order.indexOf(a), ib = order.indexOf(b);
        return (ia === -1 ? 999 : ia) - (ib === -1 ? 999 : ib);
    }));
}

function swap(values, a, b) {
    [values[a], values[b]] = [values[b], values[a]];
}

function stringListInput(id, items, field, onChange) {
    const values = items.map(v => (v === null || v === undefined ? "" : String(v)));
    const container = h("div", { class: "repeatable-list", id });
    const label = singular(field.key);

    const emit = () => {
        const clean = values.map(v => v.trim()).filter(Boolean);
        onChange(clean.length ? clean : undefined);
    };

    const render = () => {
        container.replaceChildren(
            ...values.map((item, i) => {
                const input = h("input", { class: "app-input", value: item, "aria-label": `${label} ${i + 1}` });
                input.addEventListener("change", () => { values[i] = input.value; emit(); });
                return h("div", { class: "repeatable-list__row" },
                    h("div", { class: "reorder-btns" },
                        iconButton("chevron-up", "Move up", () => { swap(values, i, i - 1); render(); emit(); }, { disabled: i === 0, size: 11 }),
                        iconButton("chevron-down", "Move down", () => { swap(values, i, i + 1); render(); emit(); }, { disabled: i === values.length - 1, size: 11 }),
                    ),
                    input,
                    iconButton("trash-2", "Remove", () => { values.splice(i, 1); render(); emit(); }, { cls: "icon-btn action-btn--delete" }),
                );
            }),
            h("button", { type: "button", class: "add-row", onClick: () => {
                values.push("");
                render();
                container.querySelectorAll("input")[values.length - 1]?.focus();
            } }, h("span", { icon: "plus", iconSize: 13 }), `Add ${label.toLowerCase()}`),
        );
    };

    render();
    return { element: container, id };
}

function objectListInput(id, field, items, onChange) {
    const values = items.map(item => ({ ...item }));
    const container = h("div", { class: "item-list", id });
    const label = singular(field.key);

    const emit = () => {
        const clean = values.map(v => orderLike(v, field.fields)).filter(v => Object.keys(v).length);
        onChange(clean.length ? clean : undefined);
    };

    const render = () => {
        container.replaceChildren(
            ...values.map((item, i) => h("div", { class: "item-card" },
                h("div", { class: "item-card__header" },
                    h("span", { class: "item-card__index", text: `${label} ${i + 1}` }),
                    h("div", { class: "item-card__actions" },
                        iconButton("chevron-up", "Move up", () => { swap(values, i, i - 1); render(); emit(); }, { disabled: i === 0 }),
                        iconButton("chevron-down", "Move down", () => { swap(values, i, i + 1); render(); emit(); }, { disabled: i === values.length - 1 }),
                        iconButton("trash-2", "Remove", () => { values.splice(i, 1); render(); emit(); }, { cls: "icon-btn action-btn--delete" }),
                    ),
                ),
                field.fields.map(sub => formRow(sub, buildInput(sub, item[sub.key], null, next => {
                    if (next === undefined) delete item[sub.key]; else item[sub.key] = next;
                    emit();
                }))),
            )),
            h("button", { type: "button", class: "add-row", onClick: () => { values.push({}); render(); } },
                h("span", { icon: "plus", iconSize: 13 }), `Add ${label.toLowerCase()}`),
        );
    };

    render();
    return { element: container, id };
}

// A mapping of names to objects, e.g. auth.users, with one row per name and
// a control for each field Glance declares on the value
function mapInput(id, field, value, onChange) {
    const rows = Object.entries(value ?? {}).map(([name, item]) => ({ name, values: { ...(item ?? {}) } }));
    const container = h("div", { class: "item-list", id });
    const noun = singular(field.key);

    const emit = () => {
        // null prototype, so a name like __proto__ is kept as a key
        const out = Object.create(null);
        const seen = new Set();
        for (const row of rows) {
            const name = row.name.trim();
            if (!name) continue;
            if (seen.has(name)) {
                toast("error", `There's already a ${noun} named "${name}". Names must be unique.`);
                return;
            }
            seen.add(name);
            const fields = Object.fromEntries(Object.entries(row.values).filter(([, v]) => v !== undefined && v !== ""));
            out[name] = orderLike(fields, field.fields);
        }
        onChange(Object.keys(out).length ? out : undefined);
    };

    const rowControl = (row, sub) => {
        const current = row.values[sub.key];
        if (sub.kind === "bool" && (current === undefined || typeof current === "boolean")) {
            return h("button", {
                type: "button", class: "chip-toggle", "aria-pressed": String(current === true), text: humanize(sub.key),
                onClick: () => { row.values[sub.key] = current ? undefined : true; render(); emit(); },
            });
        }
        if (["string", "number", "duration", "color"].includes(sub.kind) && (current === undefined || current === null || typeof current !== "object")) {
            const secret = /password/.test(sub.key) && !/hash/.test(sub.key);
            const input = h("input", {
                class: "app-input", type: secret ? "password" : "text", placeholder: sub.key,
                value: current === undefined || current === null ? "" : String(current), "aria-label": humanize(sub.key),
                autocomplete: secret ? "new-password" : "off",
            });
            input.addEventListener("change", () => { row.values[sub.key] = readScalar(sub, input.value); emit(); });
            return input;
        }
        return null;
    };

    const render = () => {
        container.replaceChildren(
            ...rows.map((row, i) => {
                const name = h("input", { class: "app-input user-row__name", value: row.name, placeholder: "name", "aria-label": `${humanize(noun)} name` });
                name.addEventListener("change", () => { row.name = name.value; emit(); });
                const simple = field.fields.map(sub => rowControl(row, sub));
                const complex = field.fields.filter((sub, j) => !simple[j]);
                return h("div", { class: "item-card" },
                    h("div", { class: "user-row" },
                        name,
                        ...simple.filter(Boolean),
                        iconButton("trash-2", `Remove ${noun}`, () => {
                            if (!confirm(`Remove "${row.name}"?`)) return;
                            rows.splice(i, 1);
                            render();
                            emit();
                        }, { cls: "icon-btn action-btn--delete" }),
                    ),
                    ...complex.map(sub => formRow(sub, buildInput(sub, row.values[sub.key], null, next => { row.values[sub.key] = next; emit(); }))),
                );
            }),
            h("button", { type: "button", class: "add-row", onClick: () => { rows.push({ name: "", values: {} }); render(); } },
                h("span", { icon: "plus", iconSize: 13 }), `Add ${noun}`),
        );
    };

    render();
    return { element: container, id };
}

function variablesSection() {
    const list = h("div", { class: "var-list" });
    const render = () => {
        if (!state.variables) {
            list.replaceChildren(h("p", { class: "panel-hint", text: "Loading…" }));
            return;
        }
        if (!state.variables.length) {
            list.replaceChildren(h("p", { class: "panel-hint" }, "None used. Reference one anywhere with ", h("code", { text: "${NAME}" }), "."));
            return;
        }
        list.replaceChildren(...state.variables.map(v => h("div", { class: "var-row" + (v.set ? "" : " var-row--unset") },
            h("span", { class: "var-row__dot" }),
            h("span", { text: v.name }),
            h("span", { class: "var-row__type", text: (v.type === "env" ? "" : v.type + ", ") + (v.set ? "set" : "not set") }),
        )));
    };
    render();
    if (!state.variables) {
        api("GET", "/variables").then(result => {
            state.variables = result.ok ? result.body.variables : [];
            render();
        });
    }
    return section("Environment variables", [
        h("p", { class: "panel-hint", text: "Variables your config references and whether Glance can resolve them. Values are never shown." }),
        list,
    ]);
}

//
// Validate and save
//

async function validate() {
    await state.queue;
    const files = changedFiles();
    const body = files.length ? { files } : { files: [{ path: state.active, contents: currentContents(), hash: activeFile()?.hash }] };
    const result = await api("POST", "/validate", body);
    toast(result.ok ? "ok" : "error", result.ok ? "Config is valid." : describeError(result.body));
}

async function waitForReload() {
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
    if (state.busy) return;
    // lock edits first, so nothing changes between the snapshot and the reload
    state.busy = true;
    renderChrome();
    await state.queue;
    const files = changedFiles();
    if (!files.length) {
        state.busy = false;
        renderChrome();
        return;
    }

    toast("info", "Saving…", true);

    const result = await api("PUT", "/config", { files });
    if (!result.ok) {
        state.busy = false;
        renderChrome();
        toast("error", describeError(result.body));
        return;
    }

    let message = ["ok", "Saved and reloaded."];
    if (result.body.reload === "restart-required") {
        message = ["info", "Saved. File watching isn't available, so restart Glance to apply the changes."];
    } else {
        toast("info", "Saved. Reloading…", true);
        if (!(await waitForReload())) message = ["error", "Saved, but Glance didn't come back within 15 seconds. Check its logs."];
    }

    state.variables = null;
    await loadFiles({ keepActive: true });
    state.busy = false;
    renderAll();
    toast(...message);
}

async function revert() {
    if (state.busy || !confirm("Discard all unsaved changes?")) return;
    state.busy = true;
    renderChrome();
    await state.queue;
    await loadFiles({ keepActive: true });
    state.busy = false;
    renderAll();
    toast("info", "Changes discarded.");
}

//
// Wiring
//

function renderAll() {
    renderChrome();
    renderSidebar();
    renderCanvas();
    renderSettings();
}

saveButton.addEventListener("click", save);
validateButton.addEventListener("click", validate);
revertButton.addEventListener("click", revert);
yamlButton.addEventListener("click", openYamlModal);
fileSelect.addEventListener("change", () => openFile(fileSelect.value));

document.addEventListener("keydown", e => {
    if (e.key === "s" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        if (!saveButton.disabled) save();
    } else if (e.key === "Escape" && state.selected && !modalRoot.childElementCount) {
        select(null);
    }
});

window.addEventListener("beforeunload", e => {
    if (changedFiles().length > 0) e.preventDefault();
});

(async () => {
    const schema = await api("GET", "/schema");
    if (schema.ok) state.schema = schema.body;
    else toast("error", describeError(schema.body), true);
    await loadFiles();
})();
