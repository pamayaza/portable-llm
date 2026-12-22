"use strict";

(function () {
  var $ = function (id) { return document.getElementById(id); };

  var ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
  var OS_ORDER = ["windows", "linux", "macos"];
  var OS_NAMES = { windows: "Windows", linux: "Linux", macos: "macOS" };
  var STEP_NAMES = ["Where", "Runtimes", "Models", "Build"];
  var LOCK_TEXT = [
    "",
    "Choose a drive or a folder in step 1 first.",
    "Choose at least one computer type in step 2 first.",
    "Finish step 3 first. It needs at least one model."
  ];
  var STATE_TEXT = { waiting: "Waiting", running: "Running", done: "Done", failed: "Failed" };
  var STORE_TOKEN = "portable-llm.wizard.token";
  var STORE_JOB = "portable-llm.wizard.job";

  var state = {
    starting: false,
    folderSeq: 0,
    destPicks: 0, // destinations the person clicked
    info: null,
    drives: [],
    formatting: false,
    dest: null,
    releases: [],
    recommended: "",
    recommendedAged: false,
    tag: "",
    targets: [],
    selected: {},
    hostDone: false,
    vcruntime: true,
    models: [],
    inspect: null,
    licenses: {},
    plan: null,
    planKey: "",
    planSeq: 0,
    planTimer: null,
    planError: "",
    targetSeq: 0,
    open: [true, false, false, false],
    job: "",
    lastState: "",
    running: false,
    restored: false,
    shown: 0,
    pollFails: 0,
    pollTimer: null
  };
  var token = "";

  // ---- small helpers -------------------------------------------------------

  function each(list, fn) { Array.prototype.slice.call(list).forEach(fn); }

  function el(tag, className, text) {
    var e = document.createElement(tag);
    if (className) { e.className = className; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }

  function clear(node) {
    while (node.firstChild) { node.removeChild(node.firstChild); }
  }

  function icon(name) {
    return $("icon-" + name).content.firstElementChild.cloneNode(true);
  }

  function formatSize(bytes) {
    var units = ["B", "KiB", "MiB", "GiB", "TiB"];
    var v = bytes;
    var i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (i === 0 ? String(v) : v.toFixed(1)) + " " + units[i];
  }

  function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }

  function announce(text) {
    var a = $("announce");
    a.textContent = "";
    window.setTimeout(function () { a.textContent = text; }, 40);
  }

  // setText leaves the element alone when the text is the same, so a region
  // that a screen reader watches is not rewritten for nothing.
  function setText(id, text) {
    var n = $(id);
    if (n.textContent !== text) { n.textContent = text; }
  }

  function joinPath(dir, name) {
    var sep = dir.indexOf("\\") >= 0 && dir.indexOf("/") < 0 ? "\\" : "/";
    var last = dir.charAt(dir.length - 1);
    return dir + (last === "\\" || last === "/" ? "" : sep) + name;
  }

  // People often paste a path with quotes (Windows "Copy as path").
  function cleanPath(raw) {
    var p = raw.trim();
    if (p.length >= 2 && p.charAt(0) === '"' && p.charAt(p.length - 1) === '"') { p = p.slice(1, -1).trim(); }
    return p;
  }

  function safeGet(store, key) {
    try { return store.getItem(key) || ""; } catch (e) { return ""; }
  }
  function safeSet(store, key, value) {
    try {
      if (value) { store.setItem(key, value); } else { store.removeItem(key); }
    } catch (e) { /* storage may be blocked; the wizard still works */ }
  }

  function reducedMotion() {
    return !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
  }

  function showAlert(id, msg) { setText(id, msg || ""); }

  // disableKeepFocus disables a button without losing the keyboard focus: a
  // focused button that becomes disabled drops the focus to the page body.
  function disableKeepFocus(btn, fallbackId) {
    if (document.activeElement === btn) {
      var fb = $(fallbackId);
      if (fb) { fb.focus({ preventScroll: true }); }
    }
    btn.disabled = true;
  }

  // ---- talking to llm-wizard -------------------------------------------------

  function readError(resp) {
    var fallback = "The request failed (HTTP " + resp.status + ").";
    return resp.json().then(function (body) {
      return body && body.error ? body.error : fallback;
    }, function () {
      return fallback;
    });
  }

  function api(method, path, body) {
    var opts = { method: method, cache: "no-store", headers: { "Accept": "application/json", "X-Wizard-Token": token } };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    return fetch(path, opts).then(function (resp) {
      if (!resp.ok) {
        return readError(resp).then(function (msg) {
          var err = new Error(resp.status === 403
            ? "This page lost its permission to talk to llm-wizard. Close this tab and open the link shown in the llm-wizard window again."
            : msg);
          err.status = resp.status;
          throw err;
        });
      }
      return resp.json();
    }, function () {
      var err = new Error("Could not reach llm-wizard. Check that its window is still open.");
      err.status = 0;
      throw err;
    });
  }

  function fatal(msg) {
    $("loading").hidden = true;
    $("wizard").hidden = true;
    $("steps").hidden = true;
    var e = $("fatal");
    e.textContent = msg;
    e.hidden = false;
  }

  // ---- option cards ----------------------------------------------------------

  // One selectable card: a native radio button or checkbox (keyboard and
  // screen reader friendly) with a card drawn around it.
  function makeOption(type, name, value, selected, disabled, iconName, title, mono) {
    var label = el("label", type === "checkbox" ? "option option--check" : "option");
    var input = document.createElement("input");
    input.type = type;
    input.name = name;
    input.value = value;
    input.checked = selected;
    input.disabled = disabled;
    var body = el("span", "option__body");
    if (iconName) {
      var ic = el("span", "option__icon");
      ic.appendChild(icon(iconName));
      body.appendChild(ic);
    }
    var main = el("span", "option__main");
    main.appendChild(el("span", mono ? "option__title option__title--mono" : "option__title", title));
    body.appendChild(main);
    body.appendChild(el("span", "option__led"));
    label.appendChild(input);
    label.appendChild(body);
    return { label: label, input: input, main: main };
  }

  function badge(text, kind) {
    return el("span", kind ? "badge badge--" + kind : "badge", text);
  }

  // ---- step 1: where -----------------------------------------------------------

  function driveRank(d) { return d.removable ? 0 : (d.system ? 2 : 1); }

  function sortDrives(list) {
    return list.map(function (d, i) { return { d: d, i: i }; }).sort(function (a, b) {
      return driveRank(a.d) - driveRank(b.d) || a.i - b.i;
    }).map(function (x) { return x.d; });
  }

  function driveTitle(d) {
    return d.label ? d.label + " (" + d.path + ")" : d.path;
  }

  function sizeBadge(d) {
    if (d.size > 0) { return badge(formatSize(d.free) + " free of " + formatSize(d.size)); }
    if (d.free > 0) { return badge(formatSize(d.free) + " free"); }
    return null;
  }

  function destFromDrive(d) {
    return { path: d.path, title: driveTitle(d), kind: "drive", fs: d.filesystem, size: d.size, free: d.free };
  }

  function renderDrives() {
    var box = $("drives");
    clear(box);
    var keep = state.dest && state.dest.kind === "drive" ? state.dest.path : "";
    var list = sortDrives(state.drives);
    var anyRemovable = false;
    var stillThere = false;
    list.forEach(function (d) {
      if (d.removable) { anyRemovable = true; }
      var selected = d.path === keep;
      if (selected) { stillThere = true; }
      var o = makeOption("radio", "dest", d.path, selected, !!d.system, d.removable ? "usb" : "drive", driveTitle(d), false);
      var badges = el("span", "badges");
      if (d.removable) { badges.appendChild(badge("USB drive", "rec")); }
      if (d.system) { badges.appendChild(badge("System drive", "warn")); }
      if (d.filesystem) { badges.appendChild(badge(d.filesystem)); }
      var sb = sizeBadge(d);
      if (sb) { badges.appendChild(sb); }
      o.main.appendChild(badges);
      (d.warnings || []).forEach(function (w) { o.main.appendChild(el("span", "option__warn", w)); });
      o.input.addEventListener("change", function () { state.destPicks++; chooseDest(destFromDrive(d)); });
      box.appendChild(o.label);
    });
    $("drives-none").hidden = anyRemovable;
    $("format-open").hidden = !state.drives.some(function (d) { return d.canFormat; });
    if (keep && !stillThere) { chooseDest(null); }
  }

  function loadDrives() {
    $("drives-loading").hidden = false;
    $("drives-refresh").disabled = true;
    showAlert("drives-error", "");
    return api("GET", "/api/drives").then(function (body) {
      state.drives = body.drives || [];
      renderDrives();
      if (!$("format-panel").hidden && !state.formatting) { fillFormatDrives(); updateFormatGo(); }
      if (state.dest && state.dest.kind === "drive") {
        state.drives.forEach(function (d) {
          if (d.path === state.dest.path) { chooseDest(destFromDrive(d)); }
        });
      }
      state.planKey = ""; // free space may have changed: plan again
      updateAll();
      announce(state.drives.length === 0 ? "No drives found." : plural(state.drives.length, "drive", "drives") + " found.");
    }).catch(function (err) {
      showAlert("drives-error", "Could not list the drives: " + err.message);
    }).then(function () {
      $("drives-loading").hidden = true;
      $("drives-refresh").disabled = false;
    });
  }

  // ---- formatting a drive (Windows only; the server decides what is allowed) ----

  function driveLetter(path) {
    var m = /^([A-Za-z]):/.exec(path || "");
    return m ? m[1].toUpperCase() : "";
  }

  function selectedFormatDrive() {
    var path = $("format-drive").value;
    var found = null;
    state.drives.forEach(function (d) { if (d.path === path) { found = d; } });
    return found;
  }

  function updateFormatGo() {
    var d = selectedFormatDrive();
    var typed = $("format-confirm").value.trim().replace(/:$/, "").toUpperCase();
    $("format-go").disabled = !d || typed === "" || typed !== driveLetter(d.path) || state.formatting;
  }

  // fillFormatDrives (re)builds the list of drives the person may format. When
  // the drive that was selected is no longer there, or is not shown with the
  // same name and size, the typed confirmation is cleared: it was for another
  // drive.
  function fillFormatDrives() {
    var sel = $("format-drive");
    var prev = sel.value;
    var prevText = sel.selectedIndex >= 0 ? sel.options[sel.selectedIndex].textContent : "";
    clear(sel);
    var same = false;
    state.drives.forEach(function (d) {
      if (!d.canFormat) { return; }
      var text = driveTitle(d) + " - " + (d.filesystem || "unknown") + ", " + formatSize(d.size);
      var o = el("option", "", text);
      o.value = d.path;
      sel.appendChild(o);
      if (d.path === prev && text === prevText) { same = true; }
    });
    if (same) { sel.value = prev; } else { $("format-confirm").value = ""; }
  }

  function setFormatBusy(busy) {
    ["format-drive", "format-fs", "format-label", "format-confirm", "format-open"].forEach(function (id) { $(id).disabled = busy; });
    $("format-cancel").disabled = busy;
  }

  function openFormat() {
    if (state.formatting) { return; }
    fillFormatDrives();
    $("format-confirm").value = "";
    showAlert("format-error", "");
    $("format-done").hidden = true;
    $("format-status").hidden = true;
    $("format-panel").hidden = false;
    updateFormatGo();
    $("format-title").focus();
  }

  function closeFormat() {
    $("format-panel").hidden = true;
    showAlert("format-error", "");
  }

  function runFormat() {
    var d = selectedFormatDrive();
    if (!d || state.formatting) { return; }
    state.formatting = true;
    disableKeepFocus($("format-go"), "format-title");
    setFormatBusy(true);
    $("format-status").hidden = false;
    announce("Formatting drive " + d.path + ". Accept the administrator prompt if Windows shows one.");
    showAlert("format-error", "");
    var label = $("format-label").value;
    api("POST", "/api/format", {
      path: d.path, filesystem: $("format-fs").value, label: label, confirm: $("format-confirm").value,
      size: d.size, currentFilesystem: d.filesystem || "", currentLabel: d.label || ""
    }).then(function (r) {
      closeFormat();
      var done = $("format-done");
      done.textContent = "Drive " + r.path + " was formatted and is named " + r.label + ". It is empty now: choose it below.";
      done.hidden = false;
      announce("Drive " + r.path + " formatted.");
      return loadDrives().then(function () {
        if (!$("format-open").hidden) { $("format-open").focus(); }
      });
    }).catch(function (err) {
      showAlert("format-error", err.message);
    }).then(function () {
      state.formatting = false;
      setFormatBusy(false);
      $("format-status").hidden = true;
      updateFormatGo();
    });
  }

  function chooseDest(dest) {
    state.dest = dest;
    if (dest && dest.kind === "drive") {
      clear($("folder-result"));
      showAlert("folder-error", "");
    }
    updateAll();
  }

  function renderFolder(r) {
    var box = $("folder-result");
    clear(box);
    var dest = { path: r.path, title: r.path, kind: "folder", fs: r.filesystem, size: r.size, free: r.free };
    var o = makeOption("radio", "dest", r.path, true, false, "folder", r.path, false);
    var badges = el("span", "badges");
    badges.appendChild(badge("Folder"));
    if (r.filesystem) { badges.appendChild(badge(r.filesystem)); }
    var sb = sizeBadge(r);
    if (sb) { badges.appendChild(sb); }
    o.main.appendChild(badges);
    (r.warnings || []).forEach(function (w) { o.main.appendChild(el("span", "option__warn", w)); });
    o.input.addEventListener("change", function () { state.destPicks++; chooseDest(dest); });
    box.appendChild(o.label);
    chooseDest(dest);
  }

  function onFolderSubmit(ev) {
    ev.preventDefault();
    showAlert("folder-error", "");
    var path = cleanPath($("folder").value);
    if (path === "") {
      showAlert("folder-error", "Type the path of a folder first, for example E:\\ or /media/usb.");
      $("folder").focus();
      return;
    }
    disableKeepFocus($("folder-check"), "folder");
    var seq = ++state.folderSeq;
    var picksBefore = state.destPicks;
    api("POST", "/api/folder", { path: path }).then(function (r) {
      if (seq !== state.folderSeq) { return; } // a newer check replaced this one
      // Not state.dest itself: a drive refresh replaces it without any choice.
      if (state.destPicks !== picksBefore) {
        // The person chose a drive or folder while this check ran: keep that choice.
        announce("The folder check finished, but you chose another destination meanwhile, so it was not changed. Press Check again to use that folder.");
        return;
      }
      if (!r.exists) {
        showAlert("folder-error", "That folder does not exist yet. Create it in your file manager, then press Check again.");
        return;
      }
      renderFolder(r);
      state.planKey = ""; // the drive may have changed: plan again
      updateAll();
      announce("Folder checked and chosen.");
    }).catch(function (err) {
      if (seq === state.folderSeq) { showAlert("folder-error", err.message); }
    }).then(function () {
      if (seq === state.folderSeq) { $("folder-check").disabled = false; }
    });
  }

  // ---- step 2: runtimes ----------------------------------------------------------

  function releaseLabel(r) {
    var text = r.tag;
    if (r.published) { text += " - " + r.published.slice(0, 10); }
    if (r.tag === state.recommended) { return text + " - recommended"; }
    if (r.prerelease) { text += " (pre-release)"; }
    return text;
  }

  function renderReleases() {
    var sel = $("release");
    clear(sel);
    state.releases.forEach(function (r) {
      var o = document.createElement("option");
      o.value = r.tag;
      o.textContent = releaseLabel(r);
      sel.appendChild(o);
    });
    state.tag = state.recommended || (state.releases[0] ? state.releases[0].tag : "");
    sel.value = state.tag;
    releaseHelp();
  }

  function releaseHelp() {
    var text = "";
    if (state.tag && state.tag === state.recommended) {
      if (state.recommendedAged) {
        text = "This is the recommended release: the newest one that is at least a day old and has the files the wizard needs. Older ones are there in case it misbehaves on your computers.";
      } else {
        text = "This is the recommended release: the newest one that has the files the wizard needs. No release was a day old yet. Older ones are there in case it misbehaves on your computers.";
      }
      var rel = state.releases.filter(function (r) { return r.tag === state.tag; })[0];
      if (rel && rel.prerelease) {
        text += " GitHub labels it a pre-release; that is the publisher's label, and the wizard still checks every file it downloads.";
      }
    } else if (state.recommended) {
      text = "The recommended release is " + state.recommended + ". Pick another only if you have a reason to.";
    }
    setText("release-help", text);
  }

  function loadReleases() {
    return api("GET", "/api/releases").then(function (body) {
      state.releases = body.releases || [];
      state.recommended = body.recommended || "";
      state.recommendedAged = body.recommendedAged === true;
      if (state.releases.length === 0) {
        throw new Error("No llama.cpp releases were found. Check your internet connection and try again.");
      }
      renderReleases();
      return loadTargets();
    }).catch(function (err) {
      targetsFailed("Could not load the releases: " + err.message);
    });
  }

  function targetsFailed(msg) {
    $("targets-loading").hidden = true;
    clear($("targets"));
    state.targets = [];
    setText("targets-error-text", msg);
    $("targets-error").hidden = false;
    updateAll();
  }

  function hostTargetId() {
    var info = state.info;
    var first = "";
    for (var i = 0; i < state.targets.length; i++) {
      var t = state.targets[i];
      if (t.os === info.os && t.arch === info.arch) {
        if (t.backend === "cpu") { return t.id; }
        if (!first) { first = t.id; }
      }
    }
    return first;
  }

  function launcherFound(t) {
    var list = state.info.launchers || [];
    for (var i = 0; i < list.length; i++) {
      if (list[i].os === t.os && list[i].arch === t.arch) { return !!list[i].found; }
    }
    return false;
  }

  function loadTargets() {
    var seq = ++state.targetSeq;
    var tag = state.tag;
    $("targets-loading").hidden = false;
    $("targets-error").hidden = true;
    clear($("targets"));
    return api("GET", "/api/targets?tag=" + encodeURIComponent(tag)).then(function (body) {
      if (seq !== state.targetSeq) { return; }
      state.targets = body.targets || [];
      var ids = {};
      state.targets.forEach(function (t) { ids[t.id] = true; });
      var dropped = 0;
      Object.keys(state.selected).forEach(function (id) {
        if (!ids[id]) { delete state.selected[id]; dropped++; }
      });
      if (!state.hostDone && state.targets.length > 0) {
        state.hostDone = true;
        var host = hostTargetId();
        if (host) { state.selected[host] = true; }
      }
      $("targets-loading").hidden = true;
      renderTargets();
      setText("targets-dropped", "");
      if (dropped > 0) {
        setText("targets-dropped", plural(dropped, "choice was", "choices were") + " unchecked because this release does not have it.");
        announce(plural(dropped, "choice was", "choices were") + " unchecked because this release does not have it.");
      }
      updateAll();
    }).catch(function (err) {
      if (seq !== state.targetSeq) { return; }
      targetsFailed("Could not load the files of release " + tag + ": " + err.message);
    });
  }

  function osName(os) { return OS_NAMES[os] || os; }

  // The simple choices stay in view; graphics card variants for other computers
  // (CUDA among them) and the file names go under Advanced.
  function isSimpleTarget(t) {
    if (t.backend === "cpu") { return true; }
    return t.backend === "vulkan" && t.os === state.info.os && t.arch === state.info.arch;
  }

  function renderTargetGroups(box, list, withFiles) {
    var groups = {};
    var order = OS_ORDER.slice();
    list.forEach(function (t) {
      if (!groups[t.os]) {
        groups[t.os] = [];
        if (order.indexOf(t.os) < 0) { order.push(t.os); }
      }
      groups[t.os].push(t);
    });
    order.forEach(function (os) {
      if (!groups[os]) { return; }
      var fs = el("fieldset", "group");
      var lg = el("legend", "", osName(os));
      if (os === state.info.os) { lg.appendChild(el("span", "", "this computer")); }
      fs.appendChild(lg);
      var opts = el("div", "options");
      groups[os].forEach(function (t) {
        var o = makeOption("checkbox", "target", t.id, !!state.selected[t.id], false, t.backend === "cpu" ? "cpu" : "gpu", t.label, false);
        var badges = el("span", "badges");
        badges.appendChild(badge(formatSize(t.size)));
        if (t.backend === "cpu" && launcherFound(t)) { badges.appendChild(badge("safe choice", "rec")); }
        badges.appendChild(t.verified ? badge("checksum published", "ok") : badge("no published checksum", "warn"));
        if (!launcherFound(t)) { badges.appendChild(badge("start program (llm-run) not found", "warn")); }
        o.main.appendChild(badges);
        if (t.note) { o.main.appendChild(el("span", "option__text", t.note)); }
        if (withFiles) {
          o.main.appendChild(el("span", "option__text option__text--mono", t.archive + (t.extra && t.extra.length ? " + " + t.extra.join(" + ") : "")));
        }
        o.input.addEventListener("change", function () {
          if (o.input.checked) { state.selected[t.id] = true; } else { delete state.selected[t.id]; }
          updateAll();
        });
        opts.appendChild(o.label);
      });
      fs.appendChild(opts);
      box.appendChild(fs);
    });
  }

  function renderTargets() {
    var box = $("targets");
    var more = $("targets-adv");
    clear(box);
    clear(more);
    var simple = state.targets.filter(isSimpleTarget);
    var rest = state.targets.filter(function (t) { return !isSimpleTarget(t); });
    renderTargetGroups(box, simple, false);
    renderTargetGroups(more, rest, true);
    $("targets-adv-title").hidden = rest.length === 0;
    if (rest.some(function (t) { return state.selected[t.id]; })) { $("adv-2").open = true; }
  }

  function selectedIds() {
    return state.targets.filter(function (t) { return state.selected[t.id]; }).map(function (t) { return t.id; });
  }

  function selectedTargets() {
    return state.targets.filter(function (t) { return state.selected[t.id]; });
  }

  function updateTargetNotes() {
    var chosen = selectedTargets();
    var unverified = chosen.filter(function (t) { return !t.verified; }).length;
    setText("targets-warn", unverified > 0
      ? plural(unverified, "chosen file comes", "chosen files come") + " without a published checksum. The wizard cannot prove that download is intact, and the plan will say so."
      : "");
    var missing = [];
    var hasX64 = chosen.some(function (t) { return t.os === "windows" && t.arch === "amd64"; });
    chosen.forEach(function (t) {
      // With the x64 Windows target ticked, one x64 llm-run.exe serves both processors (the server does the same).
      if (hasX64 && t.os === "windows" && t.arch !== "amd64") { return; }
      var n = osName(t.os) + (t.arch === "arm64" ? " (ARM)" : "");
      if (!launcherFound(t) && missing.indexOf(n) < 0) { missing.push(n); }
    });
    setText("targets-launch", missing.length > 0
      ? "llm-run (the small program that starts the model from the stick) for " + missing.join(", ") + " was not found next to llm-wizard. The stick would hold the runtime but could not be started by double-click there."
      : "");
    var win = chosen.some(function (t) { return t.os === "windows"; });
    $("vcruntime").disabled = !win;
    $("vcruntime").checked = win && state.vcruntime;
    setText("vc-help", win
      ? "Some Windows PCs need this free Microsoft component before the model can start. Adding it should let those PCs start without installing anything (tried once in a virtual machine). The files stay under Microsoft's own terms."
      : "Only needed for Windows PCs. Tick a Windows computer above to use it.");
  }

  // ---- step 3: models ----------------------------------------------------------

  function modelKey(m) { return m.kind === "hf" ? "hf:" + m.repo + "/" + m.file : "file:" + m.path; }

  function hasModel(key) {
    return state.models.some(function (m) { return modelKey(m) === key; });
  }

  function addModel(m) {
    if (hasModel(modelKey(m))) { return false; }
    state.models.push(m);
    renderChosen();
    updateAll();
    return true;
  }

  function removeModel(key) {
    state.models = state.models.filter(function (m) { return modelKey(m) !== key; });
    syncFileChecks();
    renderChosen();
    updateAll();
  }

  function syncFileChecks() {
    each(document.querySelectorAll('#files input[type="checkbox"]'), function (input) {
      input.checked = hasModel(input.getAttribute("data-key"));
    });
  }

  function idProblem(m, index) {
    var id = m.id;
    if (id === "") { return ""; }
    if (!ID_RE.test(id)) {
      return "Use only letters, digits, dots, dashes and underscores, and start with a letter or digit.";
    }
    for (var i = 0; i < state.models.length; i++) {
      if (i !== index && state.models[i].id === id) { return "Another model already uses this id."; }
    }
    return "";
  }

  function anyIdProblem() {
    return state.models.some(function (m, i) { return idProblem(m, i) !== ""; });
  }

  function fileName(m) {
    if (m.kind === "hf") { return m.file; }
    var parts = m.path.split(/[\\/]/);
    return parts[parts.length - 1] || m.path;
  }

  // idRows holds the id field and the message line of every chosen model, in
  // the order of state.models.
  var idRows = [];

  // refreshIdProblems shows or clears the message under every model id: a
  // problem of one id can also concern another row (a duplicate).
  function refreshIdProblems() {
    idRows.forEach(function (row, i) {
      var m = state.models[i];
      if (!m) { return; }
      var msg = idProblem(m, i);
      row.input.setAttribute("aria-invalid", msg ? "true" : "false");
      row.problem.textContent = msg;
      if (msg) { row.details.open = true; }
    });
  }

  function renderChosen() {
    var list = $("chosen");
    clear(list);
    idRows = [];
    setText("chosen-count", state.models.length > 0 ? "(" + state.models.length + ")" : "");
    $("chosen-empty").hidden = state.models.length > 0;
    state.models.forEach(function (m, i) {
      var li = el("li", "chosen__item");
      var head = el("div", "chosen__head");
      var main = el("div", "chosen__main");
      main.appendChild(el("span", "chosen__name", fileName(m)));
      var badges = el("span", "badges");
      badges.appendChild(badge(m.kind === "hf" ? "Hugging Face" : "On this computer", m.kind === "hf" ? "rec" : ""));
      if (m.kind === "hf") {
        badges.appendChild(badge(m.repo));
        if (m.size > 0) { badges.appendChild(badge(formatSize(m.size))); }
        badges.appendChild(m.sha256 ? badge("checksum published", "ok") : badge("no published checksum", "warn"));
      } else {
        badges.appendChild(badge("size is checked in step 4"));
      }
      main.appendChild(badges);
      head.appendChild(main);
      var rm = el("button", "btn btn--small btn--danger", "Remove");
      rm.type = "button";
      rm.setAttribute("aria-label", "Remove " + fileName(m) + " from the list");
      rm.addEventListener("click", function () {
        removeModel(modelKey(m));
        announce(fileName(m) + " removed.");
        $("hf-ref").focus();
      });
      head.appendChild(rm);
      li.appendChild(head);

      var adv = el("details", "item-adv");
      adv.appendChild(el("summary", "", "Advanced"));
      var lab = el("label", "field-label", "Model id (optional)");
      var inputId = "model-id-" + i;
      lab.setAttribute("for", inputId);
      var input = el("input", "input");
      input.id = inputId;
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
      input.maxLength = 64;
      input.value = m.id;
      input.placeholder = "Same as the file name";
      var helpId = "model-id-help-" + i;
      input.setAttribute("aria-describedby", helpId);
      var help = el("p", "help", "The short name shown in the launcher. Leave it empty to use the file name.");
      help.id = helpId;
      var problem = el("p", "alert", "");
      problem.setAttribute("role", "alert");
      input.addEventListener("input", function () {
        m.id = input.value.trim();
        refreshIdProblems();
        updateAll();
      });
      adv.appendChild(lab);
      adv.appendChild(input);
      adv.appendChild(help);
      adv.appendChild(problem);
      if (m.id) { adv.open = true; }
      li.appendChild(adv);
      list.appendChild(li);
      idRows.push({ input: input, problem: problem, details: adv });
    });
    refreshIdProblems();
  }

  // The page of a repository on Hugging Face, where its license is read.
  function modelPageLink(repo, text) {
    var a = el("a", "link", text);
    a.href = "https://huggingface.co/" + repo;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    return a;
  }

  function renderInspect(res) {
    state.inspect = res;
    state.licenses[res.repo] = res.license || "";
    $("inspect-result").hidden = false;
    setText("repo-title", res.repo);

    var lic = $("license");
    clear(lic);
    lic.className = res.license ? "license" : "license license--bad";
    lic.appendChild(el("div", "license__label", "License"));
    lic.appendChild(el("div", "license__name", res.license || "Not stated"));
    var licText = el("p", "", res.license
      ? "Read the license on the model page before you share a stick that holds this model: "
      : "The model page does not state a license. Find out what you are allowed to do before you share the stick: ");
    licText.appendChild(modelPageLink(res.repo, "open the model page"));
    lic.appendChild(licText);

    var gated = $("gated");
    clear(gated);
    if (res.gated) {
      gated.appendChild(el("strong", "", "Gated: needs your Hugging Face token (HF_TOKEN). "));
      gated.appendChild(document.createTextNode(state.info.hfToken
        ? "HF_TOKEN is set, so the wizard will use it. You must also have accepted the terms on the model page."
        : "HF_TOKEN is not set. A gated model needs a free Hugging Face account: accept the terms on the model page, create an access token with read permission in your Hugging Face account settings, and put it in an environment variable named HF_TOKEN (a setting that lasts until you close the window; in a console window type set HF_TOKEN=your-token in cmd, or $env:HF_TOKEN = \"your-token\" in PowerShell), then start llm-wizard again from that same window. Starting again clears your choices here, so you can instead pick a model that is not gated. The wizard never saves your token."));
    }

    var files = res.files || [];
    var hasQ4 = files.some(function (f) { return /Q4_K_M/i.test(f.path); });
    setText("files-help", files.length === 0
      ? "No GGUF files were found in this repository. Check the name, or look for one whose name ends in GGUF."
      : "Tick the files you want. Each one is added to your chosen models. " + (hasQ4
        ? "If you are not sure, Q4_K_M is a good first choice: a small file with little loss of quality. Q8_0 is bigger and closer to the original, and BF16 or F16 are the biggest and rarely needed."
        : "If you are not sure, a smaller file needs less memory and runs faster, and a bigger one is closer to the original model. BF16 or F16 are the biggest and rarely needed."));
    var box = $("files");
    clear(box);
    var opts = el("div", "options");
    files.forEach(function (f) {
      var key = "hf:" + res.repo + "/" + f.path;
      var preselect = !f.split && res.selectedFile === f.path;
      if (preselect && !hasModel(key)) {
        state.models.push({ kind: "hf", repo: res.repo, file: f.path, id: "", size: f.size, sha256: f.sha256 || "" });
        renderChosen();
      }
      var o = makeOption("checkbox", "gguf", f.path, hasModel(key), !!f.split, "model", f.path, true);
      o.input.setAttribute("data-key", key);
      var badges = el("span", "badges");
      badges.appendChild(badge(formatSize(f.size)));
      if (f.split) {
        badges.appendChild(badge("split in several parts: cannot be used", "warn"));
      } else {
        badges.appendChild(f.sha256 ? badge("checksum published", "ok") : badge("no published checksum", "warn"));
      }
      o.main.appendChild(badges);
      o.input.addEventListener("change", function () {
        if (o.input.checked) {
          addModel({ kind: "hf", repo: res.repo, file: f.path, id: "", size: f.size, sha256: f.sha256 || "" });
        } else {
          removeModel(key);
        }
      });
      opts.appendChild(o.label);
    });
    box.appendChild(opts);
    box.hidden = files.length === 0;
    updateAll();
  }

  function onInspect(ev) {
    ev.preventDefault();
    showAlert("inspect-error", "");
    var ref = $("hf-ref").value.trim();
    if (ref === "") {
      showAlert("inspect-error", "Paste the link of a Hugging Face model page, or type it as owner/name.");
      $("hf-ref").focus();
      return;
    }
    $("inspect-btn").disabled = true;
    $("inspect-loading").hidden = false;
    $("inspect-result").hidden = true;
    api("POST", "/api/model/inspect", { ref: ref }).then(function (res) {
      renderInspect(res);
      announce("Found " + plural((res.files || []).length, "GGUF file", "GGUF files") + " in " + res.repo + ".");
    }).catch(function (err) {
      showAlert("inspect-error", err.message);
    }).then(function () {
      $("inspect-btn").disabled = false;
      $("inspect-loading").hidden = true;
    });
  }

  function onLocalAdd(ev) {
    ev.preventDefault();
    showAlert("local-error", "");
    var path = cleanPath($("local-path").value);
    if (path === "") {
      showAlert("local-error", "Type the full path of a .gguf file first.");
      $("local-path").focus();
      return;
    }
    if (!/\.gguf$/i.test(path)) {
      showAlert("local-error", "The file name must end in .gguf. Other kinds of model files cannot be used.");
      $("local-path").focus();
      return;
    }
    if (!addModel({ kind: "file", path: path, id: "" })) {
      showAlert("local-error", "That file is already in your list.");
      return;
    }
    $("local-path").value = "";
    announce(fileName({ kind: "file", path: path }) + " added.");
  }

  // ---- step 4: plan and build ----------------------------------------------------

  function requestBody() {
    var chosen = selectedTargets();
    var win = chosen.some(function (t) { return t.os === "windows"; });
    var body = {
      dest: state.dest ? state.dest.path : "",
      tag: state.tag,
      targets: chosen.map(function (t) { return t.id; }),
      models: state.models.map(function (m) {
        return m.kind === "hf"
          ? { kind: "hf", repo: m.repo, file: m.file, id: m.id }
          : { kind: "file", path: m.path, id: m.id };
      }),
      vcruntime: win && state.vcruntime
    };
    if ($("reuse").checked) { body.reuse = true; }
    return body;
  }

  function planUsable() {
    var p = state.plan;
    return !!p && (p.errors || []).length === 0 && p.fits !== false;
  }

  function schedulePlan() {
    if (state.planTimer !== null) { window.clearTimeout(state.planTimer); }
    state.planTimer = window.setTimeout(runPlan, 350);
  }

  function runPlan() {
    state.planTimer = null;
    var seq = ++state.planSeq;
    var body = requestBody();
    state.planError = "";
    $("plan-loading").hidden = false;
    api("POST", "/api/plan", body).then(function (plan) {
      if (seq !== state.planSeq) { return; }
      state.plan = plan;
      state.planError = "";
    }).catch(function (err) {
      if (seq !== state.planSeq) { return; }
      state.plan = null;
      state.planError = "Could not check your choices: " + err.message;
    }).then(function () {
      if (seq !== state.planSeq) { return; }
      $("plan-loading").hidden = true;
      renderPlan();
      updateSteps();
      updateBuildButton();
    });
  }

  function stat(label, value) {
    var s = el("div", "stat");
    s.appendChild(el("span", "stat__label", label));
    s.appendChild(el("span", "stat__value", value));
    return s;
  }

  function renderPlan() {
    var box = $("plan");
    clear(box);
    var p = state.plan;
    if (state.planError) {
      box.appendChild(el("p", "alert", state.planError));
      return;
    }
    if (!p) { return; }
    var path = el("p", "plan-path", "The pack will be created at ");
    path.appendChild(el("span", "mono", p.packPath));
    box.appendChild(path);

    var stats = el("div", "stats");
    stats.appendChild(stat("To download", formatSize(p.downloadBytes)));
    stats.appendChild(stat("On the stick", formatSize(p.diskBytes)));
    stats.appendChild(stat("Free on the stick", formatSize(p.free)));
    box.appendChild(stats);

    if (p.free > 0) {
      var fit = el("div", "fit");
      var bar = el("div", "track");
      bar.setAttribute("role", "progressbar");
      bar.setAttribute("aria-valuemin", "0");
      bar.setAttribute("aria-valuemax", "100");
      bar.setAttribute("aria-labelledby", "fit-text");
      var fill = el("div", p.fits ? "track__fill" : "track__fill over");
      var pct = Math.min(100, Math.round(p.diskBytes * 100 / p.free));
      fill.style.width = pct + "%";
      bar.setAttribute("aria-valuenow", String(pct));
      bar.appendChild(fill);
      fit.appendChild(bar);
      var ft = el("p", "fit__text", p.fits
        ? "The pack uses about " + pct + "% of the free space. It fits."
        : "The pack needs " + formatSize(p.diskBytes) + " but only " + formatSize(p.free) + " is free. Choose a bigger stick or fewer models.");
      ft.id = "fit-text";
      fit.appendChild(ft);
      box.appendChild(fit);
    }

    // The way out of this error is the checkbox under Advanced: show it.
    if (p.needsReuse) { $("adv-4").open = true; }
    var errors = p.errors || [];
    if (errors.length > 0) {
      var eb = el("div", "alert-list");
      errors.forEach(function (e) { eb.appendChild(el("p", "alert", e)); });
      box.appendChild(eb);
    }
    var warnings = p.warnings || [];
    warnings.forEach(function (w) { box.appendChild(el("p", "note note--warn", w)); });

    var steps = p.steps || [];
    if (steps.length > 0) {
      box.appendChild(el("h3", "block-title", "What the wizard will do"));
      var ol = el("ol", "plan-steps");
      steps.forEach(function (s) {
        var li = el("li", "", s.title);
        if (s.bytes > 0) {
          li.appendChild(document.createTextNode(" "));
          li.appendChild(el("span", "mono", "(" + formatSize(s.bytes) + ")"));
        }
        ol.appendChild(li);
      });
      box.appendChild(ol);
    }
  }

  function renderLicenses() {
    var ul = $("licenses");
    clear(ul);
    var seen = {};
    $("licenses-title").hidden = state.models.length === 0;
    state.models.forEach(function (m) {
      if (m.kind !== "hf" || seen[m.repo]) { return; }
      seen[m.repo] = true;
      var li = el("li", "");
      li.appendChild(modelPageLink(m.repo, m.repo));
      li.appendChild(document.createTextNode(": "));
      li.appendChild(el("span", "mono", state.licenses[m.repo] || "no license stated"));
      ul.appendChild(li);
    });
    if (state.models.some(function (m) { return m.kind === "file"; })) {
      ul.appendChild(el("li", "", "Models from files on this computer: check where each one came from."));
    }
  }

  function updateBuildButton() {
    var hint = "";
    var ok = false;
    if (state.starting) {
      hint = "Starting the build...";
    } else if (state.running) {
      hint = "A build is running.";
    } else if (!allValid()) {
      hint = "Finish the steps above first.";
    } else if (state.planError) {
      hint = "The summary could not be made. Fix the problem above.";
    } else if (!state.plan) {
      hint = "Checking your choices...";
    } else if (!planUsable()) {
      hint = "Fix the problems in the summary to continue.";
    } else if (!$("ack").checked) {
      hint = "Tick the license box to continue.";
    } else {
      ok = true;
      hint = "Keep the stick plugged in and this window open while it builds.";
    }
    $("build").disabled = !ok;
    setText("build-hint", hint);
  }

  // ---- steps: validity, locking, navigation -------------------------------------

  function validity() {
    return [
      !!state.dest,
      !!state.tag && selectedIds().length > 0,
      state.models.length > 0 && !anyIdProblem()
    ];
  }

  function allValid() {
    var v = validity();
    return v[0] && v[1] && v[2];
  }

  function summaries() {
    var s = ["", "", "", ""];
    if (state.dest) { s[0] = state.dest.title; }
    var n = selectedIds().length;
    if (state.tag && n > 0) { s[1] = state.tag + ", " + plural(n, "computer type", "computer types"); }
    if (state.models.length > 0) { s[2] = plural(state.models.length, "model", "models"); }
    if (state.plan && planUsable()) { s[3] = formatSize(state.plan.diskBytes) + " on the stick"; }
    return s;
  }

  function updateSteps() {
    var v = validity();
    var open = [true, v[0], v[0] && v[1], v[0] && v[1] && v[2]];
    var sums = summaries();
    var current = 3;
    for (var k = 0; k < 3; k++) {
      if (!v[k]) { current = k; break; }
    }
    if (state.lastState === "done") { current = 4; }
    for (var i = 0; i < 4; i++) {
      var panel = $("step-" + (i + 1));
      panel.classList.toggle("is-locked", !open[i]);
      $("body-" + (i + 1)).hidden = !open[i];
      var lock = $("lock-" + (i + 1));
      lock.hidden = open[i];
      lock.textContent = open[i] ? "" : LOCK_TEXT[i];
      setText("sum-" + (i + 1), open[i] ? sums[i] : "");
      if (open[i] && !state.open[i]) { announce("Step " + (i + 1) + ", " + STEP_NAMES[i] + ", is now open."); }
      var item = $("steps").children[i];
      var stateName = !open[i] ? "locked" : (i === current ? "current" : "done");
      item.setAttribute("data-state", stateName);
      var btn = item.firstElementChild;
      btn.disabled = !open[i] || state.running;
      if (stateName === "current") { btn.setAttribute("aria-current", "step"); } else { btn.removeAttribute("aria-current"); }
      btn.lastElementChild.textContent = stateName === "done" ? " (done)" : (stateName === "locked" ? " (locked)" : "");
      var num = btn.firstElementChild;
      clear(num);
      if (stateName === "done") { num.appendChild(icon("check")); } else { num.textContent = String(i + 1); }
    }
    state.open = open;
    $("next-1").disabled = !v[0];
    $("next-2").disabled = !(v[0] && v[1]);
    $("next-3").disabled = !(v[0] && v[1] && v[2]);
    setText("hint-1", v[0] ? "" : "Choose a drive or a folder to continue.");
    setText("hint-2", v[1] ? "" : "Tick at least one computer type to continue.");
    setText("hint-3", v[2] ? "" : (state.models.length === 0 ? "Choose at least one model to continue." : "Fix the model id first."));
    var dh = $("dest-help");
    dh.textContent = state.dest
      ? "Chosen: " + state.dest.title + ". The pack will be created at " + joinPath(state.dest.path, "pack") + "."
      : "";
  }

  function updateAll() {
    updateTargetNotes();
    renderLicenses();
    if (allValid()) {
      var key = JSON.stringify(requestBody());
      if (key !== state.planKey) {
        state.planKey = key;
        state.plan = null;
        state.planError = "";
        renderPlan();
        $("plan-loading").hidden = false;
        schedulePlan();
      }
    } else {
      state.planKey = "";
      state.planSeq++;
      state.plan = null;
      state.planError = "";
      $("plan-loading").hidden = true;
      renderPlan();
    }
    updateSteps();
    updateBuildButton();
  }

  function goToStep(n) {
    var panel = $("step-" + n);
    panel.scrollIntoView({ behavior: reducedMotion() ? "auto" : "smooth", block: "start" });
    $("t" + n).focus({ preventScroll: true });
  }

  // ---- build and progress ----------------------------------------------------------

  function setBusy(busy) {
    // While a build runs the steps are tucked away so the progress is the whole page.
    if (busy) { document.body.setAttribute("data-mode", "run"); } else { document.body.removeAttribute("data-mode"); }
  }

  function startBuild() {
    showAlert("build-error", "");
    disableKeepFocus($("build"), "t4");
    state.starting = true;
    updateBuildButton();
    var body = requestBody();
    api("POST", "/api/build", body).then(function (r) {
      state.starting = false;
      state.job = r.job;
      safeSet(window.sessionStorage, STORE_JOB, r.job);
      enterRun();
      poll();
    }).catch(function (err) {
      state.starting = false;
      showAlert("build-error", "Could not start the build: " + err.message);
      updateBuildButton();
    });
  }

  function enterRun() {
    state.running = true;
    state.lastState = "";
    state.shown = 0;
    state.pollFails = 0;
    state.spokenStep = -1;
    state.spokenQuarter = 0;
    setBusy(true);
    var run = $("run");
    run.hidden = false;
    clear($("run-steps"));
    clear($("log"));
    clear($("result"));
    showAlert("run-error", "");
    var cancel = $("cancel");
    cancel.hidden = false;
    cancel.disabled = false;
    cancel.textContent = "Cancel the build";
    $("run-status").hidden = false;
    setText("t5", "Building your USB stick");
    $("run-fill").style.width = "0%";
    setText("run-title", "Starting the build...");
    setText("run-detail", "Keep this page and the llm-wizard window open, and do not unplug the stick.");
    updateSteps();
    updateBuildButton();
    run.scrollIntoView({ behavior: reducedMotion() ? "auto" : "smooth", block: "start" });
    $("t5").focus({ preventScroll: true });
  }

  function ensureRows(count) {
    var list = $("run-steps");
    while (list.children.length < count) {
      var li = el("li", "run-step");
      var head = el("div", "run-step__head");
      head.appendChild(el("span", "run-step__title"));
      head.appendChild(el("span", "run-step__amount"));
      head.appendChild(el("span", "badge"));
      var bar = el("div", "track");
      bar.setAttribute("role", "progressbar");
      bar.setAttribute("aria-valuemin", "0");
      bar.setAttribute("aria-valuemax", "100");
      bar.appendChild(el("div", "track__fill"));
      li.appendChild(head);
      li.appendChild(bar);
      li.appendChild(el("p", "run-step__detail"));
      list.appendChild(li);
    }
    while (list.children.length > count) { list.removeChild(list.lastChild); }
  }

  function renderStep(li, s) {
    var st = STATE_TEXT[s.state] ? s.state : "waiting";
    li.setAttribute("data-state", st);
    var head = li.firstElementChild;
    head.children[0].textContent = s.title;
    var total = s.total || 0;
    var done = s.done || 0;
    var amount = "";
    if (st === "done") {
      amount = total > 0 ? formatSize(total) : "";
    } else if (st === "running" || st === "failed") {
      amount = total > 0 ? formatSize(done) + " of " + formatSize(total) + " (" + Math.min(100, Math.floor(done * 100 / total)) + "%)"
        : (done > 0 ? formatSize(done) : "");
    }
    head.children[1].textContent = amount;
    var b = head.children[2];
    b.className = "badge" + (st === "done" ? " badge--ok" : (st === "failed" ? " badge--bad" : (st === "running" ? " badge--rec" : "")));
    b.textContent = STATE_TEXT[st];
    var bar = li.children[1];
    var fill = bar.firstElementChild;
    var busy = st === "running" && total <= 0;
    bar.className = busy ? "track track--busy" : "track";
    bar.setAttribute("aria-label", s.title);
    var pct = 0;
    if (st === "done") { pct = 100; } else if (total > 0) { pct = Math.min(100, Math.floor(done * 100 / total)); }
    fill.style.width = busy ? "" : pct + "%";
    if (busy) { bar.removeAttribute("aria-valuenow"); } else { bar.setAttribute("aria-valuenow", String(pct)); }
    li.lastElementChild.textContent = s.detail || "";
    li.lastElementChild.hidden = !s.detail;
  }

  function renderLog(lines) {
    var log = $("log");
    if (lines.length < state.shown) { clear(log); state.shown = 0; }
    var atBottom = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
    for (var i = state.shown; i < lines.length; i++) {
      log.appendChild(el("div", "log__line", lines[i]));
    }
    state.shown = lines.length;
    while (log.children.length > 500) { log.removeChild(log.firstChild); }
    if (atBottom) { log.scrollTop = log.scrollHeight; }
  }

  function renderJob(j) {
    var steps = j.steps || [];
    ensureRows(steps.length);
    var active = -1;
    steps.forEach(function (s, i) {
      renderStep($("run-steps").children[i], s);
      if (active < 0 && s.state === "running") { active = i; }
    });
    renderLog(j.log || []);
    var sum = 0;
    steps.forEach(function (s) {
      if (s.state === "done") { sum += 1; } else if (s.state === "running" && s.total > 0) { sum += Math.min(1, s.done / s.total); }
    });
    var overall = steps.length > 0 ? Math.floor(sum * 100 / steps.length) : 0;
    $("run-fill").style.width = (j.state === "done" ? 100 : overall) + "%";
    if (j.state === "running") {
      setText("run-detail", "About " + overall + "% done. Keep this page and the llm-wizard window open, and do not unplug the stick.");
      var title = active >= 0 ? "Step " + (active + 1) + " of " + steps.length + ": " + steps[active].title : "Working...";
      setText("run-title", title);
      // The progress box is not a live region (it changes every second).
      // Speak only when the step changes or a quarter of the work is done.
      var quarter = Math.floor(overall / 25);
      if (active >= 0 && active !== state.spokenStep) {
        state.spokenStep = active;
        state.spokenQuarter = quarter;
        announce(title);
      } else if (quarter > state.spokenQuarter) {
        state.spokenQuarter = quarter;
        announce("About " + (quarter * 25) + " percent done.");
      }
    }
  }

  function poll() {
    if (state.pollTimer !== null) { window.clearTimeout(state.pollTimer); state.pollTimer = null; }
    api("GET", "/api/job?id=" + encodeURIComponent(state.job)).then(function (j) {
      state.pollFails = 0;
      showAlert("run-error", "");
      renderJob(j);
      if (j.state === "running") {
        state.pollTimer = window.setTimeout(poll, 700);
      } else {
        finishJob(j);
      }
    }, function (err) {
      if (err.status === 404) {
        state.running = false;
        safeSet(window.sessionStorage, STORE_JOB, "");
        showAlert("run-error", "llm-wizard no longer knows this build. It may have been restarted. Start again from the steps.");
        showAfter({ state: "failed", error: "" });
        return;
      }
      if (err.status === 403) {
        // Retrying cannot help: this page no longer holds the right key.
        state.running = false;
        safeSet(window.sessionStorage, STORE_JOB, "");
        showAlert("run-error", err.message);
        $("cancel").hidden = true;
        $("run-status").hidden = true;
        return;
      }
      state.pollFails++;
      if (state.pollFails >= 3) {
        showAlert("run-error", "Lost contact with llm-wizard. Check that its window is still open. This page keeps trying.");
      }
      state.pollTimer = window.setTimeout(poll, state.pollFails >= 3 ? 2000 : 700);
    });
  }

  function onCancel() {
    var c = $("cancel");
    disableKeepFocus(c, "t5");
    c.textContent = "Cancelling...";
    api("POST", "/api/cancel", { job: state.job }).catch(function (err) {
      c.disabled = false;
      c.textContent = "Cancel the build";
      showAlert("run-error", "Could not cancel: " + err.message);
    });
  }

  function finishJob(j) {
    state.running = false;
    state.lastState = j.state;
    safeSet(window.sessionStorage, STORE_JOB, "");
    showAfter(j);
  }

  function backToSteps() {
    if (state.restored) {
      window.location.reload();
      return;
    }
    $("run").hidden = true;
    state.job = "";
    state.lastState = "";
    setBusy(false);
    state.planKey = "";
    updateAll();
    goToStep(4);
  }

  function list(tag, items, className) {
    var ul = el(tag, className || "");
    items.forEach(function (t) { ul.appendChild(el("li", "", t)); });
    return ul;
  }

  function backButton(label) {
    var b = el("button", "btn btn--secondary", label);
    b.type = "button";
    b.addEventListener("click", backToSteps);
    return b;
  }

  function showAfter(j) {
    $("cancel").hidden = true;
    $("run-status").hidden = true;
    var result = $("result");
    clear(result);
    var box = el("div", "result");
    if (j.state === "done") {
      setText("t5", "Build finished");
      box.className = "result result--ok";
      var r = j.result || {};
      var h = el("h3", "", "Your USB stick is ready");
      h.id = "result-title";
      h.tabIndex = -1;
      box.appendChild(h);
      box.appendChild(el("p", "", "The pack is here:"));
      box.appendChild(el("span", "code", r.packPath || ""));
      if ((r.summary || []).length > 0) {
        box.appendChild(el("h4", "", "What is in the pack"));
        box.appendChild(list("ul", r.summary));
      }
      if ((r.warnings || []).length > 0) {
        box.appendChild(el("h4", "", "Please read"));
        r.warnings.forEach(function (w) { box.appendChild(el("p", "note note--warn", w)); });
      }
      box.appendChild(el("h4", "", "What to do next"));
      box.appendChild(list("ol", [
        "Eject the stick safely with your system's eject option before you unplug it. Pulling it out too early can damage the files.",
        "Plug it into another computer, open the stick, open the folder named pack and run llm-run (llm-run.exe on Windows, llm-run-macos on macOS). It opens a page where you choose a model and press Start.",
        "Test it on a different computer before you rely on it. The first start can take a few minutes from a USB stick.",
        "Read the license of every model before you share the stick."
      ]));
      box.appendChild(backButton("Change something and build again"));
    } else if (j.state === "cancelled") {
      setText("t5", "Build cancelled");
      var hc = el("h3", "", "The build was cancelled");
      hc.id = "result-title";
      hc.tabIndex = -1;
      box.appendChild(hc);
      box.appendChild(el("p", "", "Files already copied stay on the stick. To carry on, go back and press Build again: model downloads from Hugging Face pick up where they stopped."));
      box.appendChild(backButton("Back to the steps"));
    } else {
      setText("t5", "Build stopped");
      var hf = el("h3", "", "The build did not finish");
      hf.id = "result-title";
      hf.tabIndex = -1;
      box.appendChild(hf);
      if (j.error) { box.appendChild(el("p", "alert", j.error)); }
      box.appendChild(el("h4", "", "How to carry on"));
      box.appendChild(list("ul", [
        "Read the message above and fix the cause, for example free some space or plug the stick back in.",
        "Go back and press Build again. Model downloads from Hugging Face pick up where they stopped.",
        "If it keeps failing, copy the log below when you ask for help."
      ]));
      box.appendChild(backButton("Back to the steps"));
    }
    result.appendChild(box);
    updateSteps();
    updateBuildButton();
    var rt = $("result-title");
    rt.scrollIntoView({ behavior: reducedMotion() ? "auto" : "smooth", block: "start" });
    rt.focus({ preventScroll: true });
  }

  // ---- start-up ----------------------------------------------------------------------

  function restoreJob(id) {
    return api("GET", "/api/job?id=" + encodeURIComponent(id)).then(function (j) {
      state.job = id;
      state.restored = true;
      $("loading").hidden = true;
      $("wizard").hidden = false;
      state.running = true;
      enterRun();
      renderJob(j);
      if (j.state === "running") { poll(); } else { finishJob(j); }
      return true;
    }, function () {
      safeSet(window.sessionStorage, STORE_JOB, "");
      return false;
    });
  }

  function wire() {
    $("steps").hidden = false;
    $("refresh-icon").replaceWith(icon("refresh"));
    $("build-icon").replaceWith(icon("play"));
    $("drives-refresh").addEventListener("click", loadDrives);
    $("format-open").addEventListener("click", openFormat);
    $("format-cancel").addEventListener("click", closeFormat);
    $("format-go").addEventListener("click", runFormat);
    $("format-confirm").addEventListener("input", updateFormatGo);
    $("format-drive").addEventListener("change", updateFormatGo);
    $("folder-form").addEventListener("submit", onFolderSubmit);
    $("inspect-form").addEventListener("submit", onInspect);
    $("local-form").addEventListener("submit", onLocalAdd);
    $("targets-retry").addEventListener("click", function () {
      $("targets-error").hidden = true;
      if (state.releases.length === 0) { loadReleases(); } else { loadTargets(); }
    });
    $("release").addEventListener("change", function () {
      state.tag = $("release").value;
      releaseHelp();
      updateAll();
      loadTargets();
    });
    $("vcruntime").addEventListener("change", function () {
      state.vcruntime = $("vcruntime").checked;
      updateAll();
    });
    $("ack").addEventListener("change", updateBuildButton);
    $("reuse").addEventListener("change", updateAll);
    $("build").addEventListener("click", startBuild);
    $("cancel").addEventListener("click", onCancel);
    each(document.querySelectorAll("[data-next]"), function (b) {
      b.addEventListener("click", function () { goToStep(Number(b.getAttribute("data-next"))); });
    });
    each(document.querySelectorAll("[data-go]"), function (b) {
      b.addEventListener("click", function () { goToStep(Number(b.getAttribute("data-go"))); });
    });
    window.addEventListener("beforeunload", function (ev) {
      if (state.running) {
        ev.preventDefault();
        ev.returnValue = "";
      }
    });
  }

  // getSession trades the one-time code of the address (#k=...) for the key of
  // this session. The code works once, so the address left in the llm-wizard
  // window is useless after this page has loaded it.
  function getSession() {
    var m = /(?:^#|&)k=([^&]*)/.exec(window.location.hash || "");
    var launch = "";
    if (m) {
      try { launch = decodeURIComponent(m[1]); } catch (e) { launch = ""; }
    }
    // Take the code out of the address bar so it is not copied or bookmarked.
    try {
      window.history.replaceState(null, "", window.location.pathname + window.location.search);
    } catch (e) { /* not fatal */ }
    var saved = safeGet(window.sessionStorage, STORE_TOKEN);
    if (launch === "") {
      return Promise.resolve(saved);
    }
    return fetch("/api/session", {
      method: "POST", cache: "no-store",
      headers: { "Accept": "application/json", "X-Wizard-Launch": launch }
    }).then(function (resp) {
      if (!resp.ok) {
        // Already used: this tab may still hold the key of its own session.
        if (saved !== "") { return saved; }
        return readError(resp).then(function (msg) { throw new Error(msg); });
      }
      return resp.json().then(function (body) {
        safeSet(window.sessionStorage, STORE_TOKEN, body.token);
        return body.token;
      });
    });
  }

  function start() {
    getSession().then(function (t) {
      token = t || "";
      if (token === "") {
        throw new Error("This page needs the link shown in the llm-wizard window, which includes a private code. Open that link, and open it only once: if you closed this tab, stop llm-wizard with Ctrl+C and start it again.");
      }
      return api("GET", "/api/info");
    }).then(function (info) {
      state.info = info;
      var saved = safeGet(window.sessionStorage, STORE_JOB);
      if (saved) {
        return restoreJob(saved).then(function (restored) { return restored ? null : info; });
      }
      return info;
    }).then(function (info) {
      if (!info) { wire(); return; }
      wire();
      $("local-path").placeholder = info.os === "windows" ? "D:\\models\\my-model.gguf" : "/home/user/models/my-model.gguf";
      $("loading").hidden = true;
      $("wizard").hidden = false;
      renderChosen();
      updateAll();
      loadDrives();
      loadReleases();
    }).catch(function (err) {
      fatal("Could not start the wizard: " + err.message);
    });
  }

  start();
})();
