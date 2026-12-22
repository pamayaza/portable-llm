// Behaviour tests of app.js on a very small stand-in for the browser. It is run
// by page_test.go with Node and needs no packages.
"use strict";
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const sleep = () => new Promise((r) => setTimeout(r, 80));

function page(releasesReply, extra) {
  const byId = {};
  const doc = { activeElement: null };
  function element() {
    const e = {
      children: [], listeners: {}, style: {}, attrs: {}, textContent: "", value: "",
      checked: false, disabled: false, hidden: false,
      get firstChild() { return this.children[0] || null; },
      appendChild(c) { this.children.push(c); return c; },
      removeChild(c) { this.children.splice(this.children.indexOf(c), 1); },
      setAttribute(k, v) { this.attrs[k] = v; },
      removeAttribute(k) { delete this.attrs[k]; },
      get firstElementChild() { return this.first || (this.first = element()); },
      get lastElementChild() { return this.last || (this.last = element()); },
      getAttribute(k) { return this.attrs[k]; },
      addEventListener(type, fn) { this.listeners[type] = fn; },
      fire(type) { this.listeners[type]({ preventDefault() {} }); },
      focus() { doc.activeElement = this; },
      scrollIntoView() {}, replaceWith() {}, querySelectorAll() { return []; },
      cloneNode() { return element(); }, open: false,
      classList: { add() {}, remove() {}, toggle() {} }
    };
    e.content = { get firstElementChild() { return element(); } };
    return e;
  }
  doc.getElementById = (id) => byId[id] || (byId[id] = element());
  doc.createElement = element;
  doc.createTextNode = (text) => ({ textContent: text, text });
  doc.getElementById("steps").children = [element(), element(), element(), element()];
  doc.querySelectorAll = () => [];

  const replies = {
    "/api/info": { os: "linux", arch: "amd64", launchers: [] },
    "/api/drives": { drives: [{ path: "/a", removable: true }, { path: "/b", removable: true }] },
    "/api/releases": { releases: [{ tag: "r1" }, { tag: "r2" }], recommended: "r1" },
    "/api/targets?tag=r1": { targets: [{ id: "t", os: "linux", arch: "amd64", backend: "cpu", size: 1 }] },
    "/api/targets?tag=r2": { targets: [] },
    "/api/plan": { steps: [], warnings: [], errors: [] }
  };
  if (releasesReply) { replies["/api/releases"] = releasesReply; }
  Object.assign(replies, extra || {});
  const held = []; // requests that wait until a test answers them
  const answer = (body) => ({ ok: true, status: 200, json: () => Promise.resolve(body) });
  const storage = (items) => ({ getItem: (k) => items[k] || null, setItem() {}, removeItem() {} });
  const window = {
    setTimeout, clearTimeout, location: { hash: "", pathname: "/", search: "" },
    history: { replaceState() {} }, addEventListener() {},
    sessionStorage: storage({ "portable-llm.wizard.token": "x" }), localStorage: storage({})
  };
  const fetch = (path) => replies[path]
    ? Promise.resolve(answer(replies[path]))
    : new Promise((resolve) => held.push({ path, reply: (body) => resolve(answer(body)) }));
  vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), { window, document: doc, fetch, console });

  const $ = doc.getElementById;
  const radios = () => $("drives").children.map((label) => label.children[0]);
  return {
    $, doc, held, radios,
    pick(i) { radios()[i].checked = true; radios()[i].fire("change"); },
    checkFolder(path) { $("folder").value = path; $("folder-form").fire("submit"); }
  };
}

// All the text of an element tree, and its elements of one tag.
const textOf = (n) => (n.text !== undefined ? n.text : "") + (n.textContent || "") + (n.children || []).map(textOf).join(" ");
const walk = (n, fn) => { fn(n); (n.children || []).forEach((c) => walk(c, fn)); };
const find = (n, fn) => { const out = []; walk(n, (x) => { if (fn(x)) { out.push(x); } }); return out; };
const cards = (box) => find(box, (x) => x.className && x.className.startsWith("option"))
  .filter((x) => x.className.startsWith("option option") && x.children[0] && x.children[0].type);
const tgt = (id, os, arch, backend) => ({ id, os, arch, backend, size: 1, label: id, archive: id + ".zip", extra: ["rt-" + id + ".zip"] });
const inspectReply = (files) => ({ repo: "o/m", license: "mit", gated: false, files });

const folder = (path) => ({ path, exists: true, warnings: [] });

const tests = {
  async "a drive refresh does not discard a folder check"() {
    const p = page(); await sleep();
    p.pick(0);
    p.checkFolder("/f");
    p.$("drives-refresh").fire("click"); await sleep();
    p.held[0].reply(folder("/f")); await sleep();
    assert.strictEqual(p.$("folder-result").children.length, 1);
    assert.strictEqual(p.$("announce").textContent, "Folder checked and chosen.");
  },
  async "a drive chosen during a folder check is kept"() {
    const p = page(); await sleep();
    p.pick(0);
    p.checkFolder("/f");
    p.pick(1);
    p.held[0].reply(folder("/f")); await sleep();
    assert.strictEqual(p.$("folder-result").children.length, 0);
    assert.match(p.$("announce").textContent, /chose another destination/);
    assert.strictEqual(p.$("folder-check").disabled, false);
  },
  async "an older folder check is ignored"() {
    const p = page(); await sleep();
    p.checkFolder("/old");
    p.checkFolder("/new");
    p.held[0].reply(folder("/old")); await sleep();
    assert.strictEqual(p.$("folder-result").children.length, 0);
    assert.strictEqual(p.$("folder-check").disabled, true);
    p.held[1].reply(folder("/new")); await sleep();
    assert.strictEqual(p.$("folder-result").children[0].children[0].value, "/new");
  },
  async "starting a build keeps the focus and the button disabled"() {
    const p = page(); await sleep();
    p.$("build").focus();
    p.$("build").fire("click");
    p.$("reuse").fire("change");
    assert.strictEqual(p.doc.activeElement, p.$("t4"));
    assert.strictEqual(p.$("build").disabled, true);
    assert.strictEqual(p.$("build-hint").textContent, "Starting the build...");
  },
  async "cancelling keeps the focus"() {
    const p = page(); await sleep();
    p.$("cancel").focus();
    p.$("cancel").fire("click");
    assert.strictEqual(p.doc.activeElement, p.$("t5"));
    assert.strictEqual(p.$("cancel").disabled, true);
  },
  async "a dropped computer type is shown on the page"() {
    const p = page(); await sleep();
    assert.strictEqual(p.$("targets-dropped").textContent, "");
    p.$("release").value = "r2";
    p.$("release").fire("change"); await sleep();
    assert.match(p.$("targets-dropped").textContent, /^1 choice was unchecked/);
  },
  async "the release text claims a day only when the release is a day old"() {
    let p = page({ releases: [{ tag: "r1" }], recommended: "r1", recommendedAged: true }); await sleep();
    assert.match(p.$("release-help").textContent, /at least a day old/);
    p = page({ releases: [{ tag: "r1" }], recommended: "r1", recommendedAged: false }); await sleep();
    const text = p.$("release-help").textContent;
    assert.doesNotMatch(text, /at least a day old/);
    assert.match(text, /No release was a day old yet/);
  },
  async "the Q4_K_M advice appears only when the repository lists that quant"() {
    const run = async (files) => {
      const p = page(null, { "/api/model/inspect": inspectReply(files) }); await sleep();
      p.$("hf-ref").value = "o/m"; p.$("inspect-form").fire("submit"); await sleep();
      return p.$("files-help").textContent;
    };
    assert.match(await run([{ path: "m-Q4_K_M.gguf", size: 1 }, { path: "m-Q8_0.gguf", size: 2 }]), /Q4_K_M is a good first choice/);
    const none = await run([{ path: "m-Q8_0.gguf", size: 2 }]);
    assert.doesNotMatch(none, /Q4_K_M/);
    assert.match(none, /If you are not sure/);
  },
  async "the license has a link to the model page"() {
    const p = page(null, { "/api/model/inspect": inspectReply([{ path: "m-Q8_0.gguf", size: 2 }]) }); await sleep();
    p.$("hf-ref").value = "o/m"; p.$("inspect-form").fire("submit"); await sleep();
    const links = find(p.$("license"), (x) => x.href);
    assert.strictEqual(links.length, 1);
    assert.strictEqual(links[0].href, "https://huggingface.co/o/m");
  },
  async "safe choice needs a launcher; the system drive is not selectable; the example path follows the system"() {
    let p = page(null, {
      "/api/info": { os: "linux", arch: "amd64", launchers: [{ os: "linux", arch: "amd64", found: true }] },
      "/api/drives": { drives: [{ path: "/", system: true }, { path: "/u", removable: true }] },
      "/api/targets?tag=r1": { targets: [tgt("linux-amd64-cpu", "linux", "amd64", "cpu"), tgt("windows-amd64-cpu", "windows", "amd64", "cpu")] }
    }); await sleep();
    const safe = (c) => find(c, (x) => x.textContent === "safe choice").length;
    const [win, lin] = cards(p.$("targets"));
    assert.strictEqual(safe(lin), 1);
    assert.strictEqual(safe(win), 0);
    assert.strictEqual(win.children[0].disabled, false); // the checkbox is not blocked
    const drives = p.radios();
    assert.strictEqual(drives.length, 2);
    assert.strictEqual(drives.filter((r) => r.disabled).length, 1);
    assert.strictEqual(drives[1].value, "/");
    assert.strictEqual(drives[1].disabled, true);
    assert.strictEqual(p.$("local-path").placeholder, "/home/user/models/my-model.gguf");
    p = page(null, { "/api/info": { os: "windows", arch: "amd64", launchers: [] } }); await sleep();
    assert.strictEqual(p.$("local-path").placeholder, "D:\\models\\my-model.gguf");
  },
  async "other graphics card variants and file names are folded under Advanced"() {
    const p = page(null, {
      "/api/targets?tag=r1": { targets: [tgt("linux-amd64-cpu", "linux", "amd64", "cpu"), tgt("windows-amd64-cuda-12", "windows", "amd64", "cuda")] }
    }); await sleep();
    const shown = cards(p.$("targets")), folded = cards(p.$("targets-adv"));
    assert.strictEqual(shown.length, 1);
    assert.strictEqual(folded.length, 1);
    assert.doesNotMatch(textOf(shown[0]), /\.zip/);
    assert.match(textOf(folded[0]), /windows-amd64-cuda-12\.zip/);
    assert.strictEqual(p.$("targets-adv-title").hidden, false);
  }
};

(async () => {
  for (const [name, test] of Object.entries(tests)) {
    try {
      await test();
    } catch (e) {
      console.log("FAIL " + name + ": " + e.stack);
      process.exitCode = 1;
    }
  }
})();
