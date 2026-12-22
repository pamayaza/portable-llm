"use strict";

(function () {
  var $ = function (id) { return document.getElementById(id); };
  var form = $("form");
  var portInput = $("port");
  var startBtn = $("start");
  var errorEl = $("error");

  // The three runtimes a pack can hold, best first. Only some are in the pack.
  var BACKENDS = [
    { id: "cuda", name: "GPU (CUDA)", icon: "gpu", text: "For NVIDIA graphics cards only." },
    { id: "vulkan", name: "GPU (Vulkan)", icon: "gpu", text: "Uses the graphics card. Works with many NVIDIA, AMD and Intel cards." },
    { id: "cpu", name: "CPU", icon: "cpu", text: "Works on every computer. Slower than a graphics card." }
  ];
  var NAMES = { cuda: "GPU (CUDA)", vulkan: "GPU (Vulkan)", cpu: "CPU" };

  var data = null;
  var backendTouched = false;
  var timer = null;
  // Set by showGone. Once llm-run is gone nothing may change the page again,
  // so a late answer of a pending request cannot undo the gone state.
  var gone = false;

  function each(list, fn) { Array.prototype.slice.call(list).forEach(fn); }

  function el(tag, className, text) {
    var e = document.createElement(tag);
    if (className) { e.className = className; }
    if (text !== undefined) { e.textContent = text; }
    return e;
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

  function fatal(msg) {
    $("loading").hidden = true;
    var e = $("fatal");
    e.textContent = msg;
    e.hidden = false;
  }

  function modelById(id) {
    for (var i = 0; i < data.models.length; i++) {
      if (data.models[i].id === id) { return data.models[i]; }
    }
    return null;
  }

  function checked(name) {
    var input = document.querySelector('input[name="' + name + '"]:checked');
    return input ? input.value : "";
  }

  function backendAvailable(id) { return data.backends.indexOf(id) >= 0; }

  // ---- options -----------------------------------------------------------

  // One selectable option: a native radio button (keyboard and screen reader
  // friendly) with a card drawn around it.
  function makeOption(name, value, selected, disabled, iconName, title, mono) {
    var label = el("label", "option");
    var input = document.createElement("input");
    input.type = "radio";
    input.name = name;
    input.value = value;
    input.checked = selected;
    input.disabled = disabled;
    var body = el("span", "option__body");
    var ic = el("span", "option__icon");
    ic.appendChild(icon(iconName));
    var main = el("span", "option__main");
    main.appendChild(el("span", mono ? "option__title option__title--mono" : "option__title", title));
    body.appendChild(ic);
    body.appendChild(main);
    body.appendChild(el("span", "led option__led"));
    label.appendChild(input);
    label.appendChild(body);
    return { label: label, input: input, main: main };
  }

  function renderModels() {
    var box = $("models");
    $("model-count").textContent = data.models.length + (data.models.length === 1 ? " model" : " models");
    data.models.forEach(function (m, i) {
      var o = makeOption("model", m.id, i === 0, false, "model", m.id, true);
      var badges = el("span", "badges");
      badges.appendChild(el("span", "badge", formatSize(m.size)));
      if (m.recommended && m.recommended.backend) {
        badges.appendChild(el("span", "badge badge--rec", "Best: " + NAMES[m.recommended.backend]));
      }
      o.main.appendChild(badges);
      o.input.addEventListener("change", onModelChange);
      box.appendChild(o.label);
    });
  }

  function renderBackends() {
    var box = $("backends");
    var first = modelById(checked("model"));
    var wanted = first && first.recommended.backend ? first.recommended.backend : data.recommended.backend;
    if (!backendAvailable(wanted)) { wanted = data.backends[0]; }
    BACKENDS.forEach(function (b) {
      var available = backendAvailable(b.id);
      var o = makeOption("backend", b.id, available && b.id === wanted, !available, b.icon, b.name, false);
      o.main.appendChild(el("span", "option__text",
        available ? b.text : "Not in this pack. Add it with llm-pack add-runtime."));
      var badges = el("span", "badges");
      if (available) {
        var rec = el("span", "badge badge--rec", "Recommended");
        rec.hidden = true;
        badges.appendChild(rec);
      } else {
        badges.appendChild(el("span", "badge", "Not in this pack"));
      }
      o.main.appendChild(badges);
      o.input.addEventListener("change", function () {
        backendTouched = true;
        refresh();
      });
      box.appendChild(o.label);
    });
  }

  // ---- things that depend on the selection ---------------------------------

  function updateFit() {
    var m = modelById(checked("model"));
    var backend = checked("backend");
    var box = $("fit");
    if (!m || !backend) { box.hidden = true; return; }

    var gpu = backend !== "cpu";
    var need = m.size + Math.floor(m.size / 5); // the file plus about 20% headroom
    var total = 0;
    if (gpu) {
      data.hardware.gpus.forEach(function (g) { if (g.vram_bytes > total) { total = g.vram_bytes; } });
    } else {
      total = data.hardware.ram_bytes;
    }
    var owner = gpu ? "Your graphics card has " : "This computer has ";
    var unit = gpu ? " of its own memory" : " of memory";
    var bar = $("fit-bar");
    var fill = $("fit-fill");
    var text = $("fit-text");
    box.hidden = false;

    if (total <= 0) {
      bar.hidden = true;
      text.textContent = "Needs about " + formatSize(need) + ". " +
        (gpu ? "The memory of the graphics card is not known." : "The memory of this computer is not known.");
      return;
    }
    bar.hidden = false;
    var pct = Math.min(100, Math.round(need * 100 / total));
    fill.style.width = pct + "%";
    fill.className = need > total ? "track__fill over" : "track__fill";
    bar.setAttribute("aria-valuenow", String(pct));
    var verdict = "it fits.";
    if (need > total) {
      verdict = gpu ? "it does not fit, so the model will run on the CPU instead." : "it may be too big for this computer.";
    }
    text.textContent = "Needs about " + formatSize(need) + ". " + owner + formatSize(total) + unit + ": " + verdict;
  }

  function refresh() {
    var m = modelById(checked("model"));
    var rec = m ? m.recommended : data.recommended;
    each(document.querySelectorAll("#backends .option"), function (opt) {
      var input = opt.querySelector("input");
      var badge = opt.querySelector(".badge--rec");
      if (badge) { badge.hidden = !(input.value === rec.backend && !input.disabled); }
    });
    var text = rec.reason;
    if (checked("backend") === rec.backend) {
      text = "Recommended: " + rec.reason;
    } else if (rec.backend) {
      text = "Recommended for this model: " + NAMES[rec.backend] + ". " + rec.reason;
    }
    $("backend-help").textContent = text;
    updateFit();
  }

  function onModelChange() {
    var m = modelById(checked("model"));
    if (m && !backendTouched && m.recommended.backend && backendAvailable(m.recommended.backend)) {
      var input = document.querySelector('input[name="backend"][value="' + m.recommended.backend + '"]');
      if (input) { input.checked = true; }
    }
    refresh();
  }

  // ---- hardware ------------------------------------------------------------

  function readout(iconName, label, value, note) {
    var k = el("div", "kpi");
    var head = el("span", "kpi__label");
    head.appendChild(icon(iconName));
    head.appendChild(document.createTextNode(label));
    k.appendChild(head);
    if (value) { k.appendChild(el("span", "kpi__value", value)); }
    if (note) { k.appendChild(el("span", "kpi__note", note)); }
    return k;
  }

  function renderHardware(hw) {
    var box = $("hardware");
    box.appendChild(readout("system", "System", hw.os + " / " + hw.arch));
    if (hw.ram_bytes > 0) { box.appendChild(readout("ram", "Memory", formatSize(hw.ram_bytes))); }
    if (hw.gpus.length === 0) {
      box.appendChild(readout("gpu", "Graphics card", "None found"));
    }
    hw.gpus.forEach(function (g) {
      box.appendChild(readout("gpu", "Graphics card", g.name,
        g.vram_bytes > 0 ? formatSize(g.vram_bytes) + " of memory" : "memory size not known"));
    });
    var support = readout("check", "Graphics support");
    var badges = el("span", "badges");
    badges.appendChild(el("span", hw.nvidia_smi ? "badge badge--ok" : "badge", "NVIDIA tools: " + (hw.nvidia_smi ? "found" : "not found")));
    badges.appendChild(el("span", hw.vulkan ? "badge badge--ok" : "badge", "Vulkan: " + (hw.vulkan ? "found" : "not found")));
    support.appendChild(badges);
    box.appendChild(support);
    $("hardware-section").hidden = false;
  }

  // ---- start ---------------------------------------------------------------

  function setBusy(busy) {
    if (gone) { return; }
    startBtn.disabled = busy;
    if (busy) { startBtn.setAttribute("aria-busy", "true"); } else { startBtn.removeAttribute("aria-busy"); }
    portInput.disabled = busy;
    $("threads").disabled = busy;
    $("file-tools").disabled = busy;
    each(document.querySelectorAll('input[type="radio"]'), function (r) {
      if (busy) {
        r.setAttribute("data-was-disabled", r.disabled ? "1" : "0");
        r.disabled = true;
      } else {
        r.disabled = r.getAttribute("data-was-disabled") === "1";
      }
    });
    $("start-label").textContent = busy ? "Starting…" : "Start";
  }

  function stopTimer() {
    if (timer !== null) { clearInterval(timer); timer = null; }
  }

  function showProgress(modelId, backend) {
    if (gone) { return; }
    var began = Date.now();
    $("progress").hidden = false;
    $("progress-title").textContent = "Loading " + modelId + " on " + NAMES[backend];
    function tick() {
      var s = Math.round((Date.now() - began) / 1000);
      $("progress-detail").textContent = "Elapsed " + s + " s. Large models can take a few minutes, " +
        "especially from a USB stick. Keep this page open.";
    }
    tick();
    stopTimer();
    timer = setInterval(tick, 1000);
  }

  function readError(resp) {
    var fallback = "The request failed (HTTP " + resp.status + ").";
    return resp.json().then(function (body) {
      return body && body.error ? body.error : fallback;
    }, function () {
      return fallback;
    });
  }

  // After a start the page stays as a panel: the chat opens in a new tab and
  // Stop shuts llm-run down, so the USB stick can be unmounted.
  function showRunning(url, notice) {
    if (gone) { return; }
    form.hidden = true;
    $("hardware-section").hidden = true;
    $("running-text").textContent = "The model is ready at " + url + ". Keep this page open while you use it, " +
      "and press Stop when you are done." + (notice ? " " + notice : "");
    $("running").hidden = false;
    $("page-title").textContent = "Model running";
    $("page-desc").textContent = "The model is loaded on this computer. Open the chat, and press Stop when you are done.";
    $("running-tag").textContent = "Ready";
    $("running-tag").hidden = false;
    var openBtn = $("open-chat");
    openBtn.addEventListener("click", function () { window.open(url, "_blank", "noopener"); });
    openBtn.focus();
  }

  $("stop").addEventListener("click", function () {
    var btn = $("stop");
    var err = $("stop-error");
    if (gone) { return; }
    err.textContent = "";
    btn.disabled = true;
    fetch("/api/stop", { method: "POST" }).then(function (resp) {
      if (gone) { return; }
      if (!resp.ok) {
        return readError(resp).then(function (msg) { throw new Error(msg); });
      }
      stopPing(); // a clean stop must not turn into "llm-run is no longer running"
      $("open-chat").disabled = true;
      $("open-chat").setAttribute("aria-disabled", "true");
      $("running-tag").hidden = true;
      $("page-title").textContent = "Stopped";
      $("page-desc").textContent = "The model is no longer running. Start llm-run again to run another one.";
      $("running-title").textContent = "Stopped";
      $("running-text").textContent = "llm-run and the model have stopped. You can close this tab and unmount the USB stick.";
    }).catch(function (e) {
      if (gone) { return; }
      err.textContent = "Could not stop: " + e.message;
      btn.disabled = false;
    });
  });

  form.addEventListener("submit", function (ev) {
    ev.preventDefault();
    if (gone) { return; }
    errorEl.textContent = "";

    var port = 0;
    var raw = portInput.value.trim();
    if (raw !== "") {
      port = Number(raw);
      if (!Number.isInteger(port) || port < 1024 || port > 65535) {
        errorEl.textContent = "The port must be a whole number from 1024 to 65535, or empty.";
        $("advanced").open = true;
        portInput.focus();
        return;
      }
    }

    var threads = 0;
    var rawThreads = $("threads").value.trim();
    if (rawThreads !== "") {
      threads = Number(rawThreads);
      if (!Number.isInteger(threads) || threads < 1 || threads > 1024) {
        errorEl.textContent = "The number of CPU threads must be a whole number from 1 to 1024, or empty.";
        $("advanced").open = true;
        $("threads").focus();
        return;
      }
    }

    var modelId = checked("model");
    var backend = checked("backend");
    setBusy(true);
    showProgress(modelId, backend);

    fetch("/api/start", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ model: modelId, backend: backend, port: port, threads: threads, file_tools: $("file-tools").checked })
    }).then(function (resp) {
      if (gone) { return null; }
      if (!resp.ok) {
        return readError(resp).then(function (msg) { throw new Error(msg); });
      }
      return resp.json();
    }).then(function (body) {
      if (gone || !body) { return; }
      stopTimer();
      showRunning(body.url, body.notice);
    }).catch(function (err) {
      if (gone) { return; }
      stopTimer();
      $("progress").hidden = true;
      errorEl.textContent = "Could not start: " + err.message;
      setBusy(false);
    });
  });

  // ---- llm-run still alive? -------------------------------------------------

  var PING_MS = 2000;
  var GONE_TEXT = "llm-run is no longer running. Close this page; start llm-run again to use the pack.";
  var pingFails = 0;
  var pingTimer = null;

  function stopPing() {
    if (pingTimer !== null) { clearInterval(pingTimer); pingTimer = null; }
  }

  function showGone() {
    gone = true;
    stopPing();
    stopTimer();
    form.hidden = true;
    $("progress").hidden = true;
    errorEl.textContent = "";
    $("stop-error").textContent = "";
    $("running-tag").hidden = true;
    $("running-text").hidden = true;
    $("page-desc").hidden = true;
    $("page-title").textContent = "Not running";
    $("running-title").textContent = "Not running";
    var e = $("gone");
    e.textContent = GONE_TEXT;
    e.hidden = false;
    startBtn.disabled = true;
    $("stop").disabled = true;
    $("open-chat").disabled = true;
    $("open-chat").setAttribute("aria-disabled", "true");
  }

  function ping() {
    fetch("/api/ping", { cache: "no-store" }).then(function (resp) {
      if (!resp.ok) { throw new Error("HTTP " + resp.status); }
      pingFails = 0;
    }).catch(function () {
      pingFails++;
      if (pingFails >= 2) { showGone(); }
    });
  }

  pingTimer = setInterval(ping, PING_MS);

  // ---- load ----------------------------------------------------------------

  function populate() {
    startBtn.insertBefore(icon("play"), $("start-label"));
    $("start-icon").remove();
    renderModels();
    renderBackends();
    renderHardware(data.hardware);
    $("files").hidden = !data.file_tools;
    refresh();
    $("loading").hidden = true;
    if (gone) { return; }
    form.hidden = false;
    var first = document.querySelector('input[name="model"]:checked');
    if (first) { first.focus(); }
  }

  fetch("/api/options", { headers: { "Accept": "application/json" } }).then(function (resp) {
    if (!resp.ok) {
      return readError(resp).then(function (msg) { throw new Error(msg); });
    }
    return resp.json();
  }).then(function (body) {
    data = body;
    if (data.running && data.url) {
      $("loading").hidden = true;
      showRunning(data.url, data.notice);
      return;
    }
    if (data.models.length === 0 || data.backends.length === 0) {
      fatal("This pack has no model or no runtime for this computer.");
      return;
    }
    populate();
  }).catch(function (err) {
    fatal("Could not load the options: " + err.message);
  });
})();
