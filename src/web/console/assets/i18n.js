(() => {
  const supportedPreferences = new Set(["auto", "zh-TW", "en", "ja", "ko"]);
  const attributeNames = ["placeholder", "title", "aria-label"];
  const ignoredSelector = [
    "[data-i18n-ignore]",
    "#brandName",
    "#sessionTitle",
    "#workspaceSelect",
    ".project-list",
    ".sessions",
    "#messages",
    ".session-content-list",
    ".provider-settings-list",
    ".plan-list",
    "pre",
    "code",
  ].join(",");

  // 介面原文是繁體中文；其他語言的對照表在 i18n/<語言>.json，選用時才載入。
  const catalogs = {};

  const sources = new Set();
  const textSources = new WeakMap();
  const attributeSources = new WeakMap();
  let preference = "auto";
  let language = "zh-TW";
  const loading = new Map();

  function normalizePreference(value) {
    return supportedPreferences.has(value) ? value : "auto";
  }

  function resolveLanguage(value) {
    if (value !== "auto") return value;
    for (const candidate of navigator.languages || [navigator.language || ""]) {
      const normalized = String(candidate).toLowerCase();
      if (normalized.startsWith("zh")) return "zh-TW";
      if (normalized.startsWith("ja")) return "ja";
      if (normalized.startsWith("ko")) return "ko";
      if (normalized.startsWith("en")) return "en";
    }
    return "zh-TW";
  }

  function translated(source) {
    return language === "zh-TW" ? source : catalogs[language]?.[source] || source;
  }

  function shouldIgnore(element) {
    return Boolean(element?.closest?.(ignoredSelector));
  }

  // originalText 找出目前文字的中文原文。畫面已改成其他內容（包括清空）時沒有原文，不能換回先前的文字。
  function originalText(current, previous) {
    if (previous?.shown === current) return previous.source;
    return sources.has(current) ? current : "";
  }

  function translateTextNode(node) {
    if (!node?.parentElement || shouldIgnore(node.parentElement)) return;
    const current = node.nodeValue || "";
    const trimmed = current.trim();
    const source = originalText(trimmed, textSources.get(node));
    if (!source) {
      textSources.delete(node);
      return;
    }
    const shown = translated(source);
    textSources.set(node, { source, shown });
    if (shown === trimmed) return;
    const leading = current.match(/^\s*/)?.[0] || "";
    const trailing = current.match(/\s*$/)?.[0] || "";
    node.nodeValue = `${leading}${shown}${trailing}`;
  }

  function translateAttribute(element, name) {
    if (!element?.hasAttribute?.(name) || shouldIgnore(element)) return;
    const current = element.getAttribute(name) || "";
    let stored = attributeSources.get(element);
    const source = originalText(current, stored?.[name]);
    if (!source) {
      if (stored) delete stored[name];
      return;
    }
    if (!stored) {
      stored = {};
      attributeSources.set(element, stored);
    }
    const shown = translated(source);
    stored[name] = { source, shown };
    if (shown !== current) element.setAttribute(name, shown);
  }

  function translateTree(root = document.body) {
    if (!root) return;
    if (root.nodeType === Node.TEXT_NODE) {
      translateTextNode(root);
      return;
    }
    if (root.nodeType !== Node.ELEMENT_NODE && root.nodeType !== Node.DOCUMENT_NODE) return;
    const element = root.nodeType === Node.ELEMENT_NODE ? root : null;
    if (element && shouldIgnore(element)) return;
    if (element) for (const name of attributeNames) translateAttribute(element, name);
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) translateTextNode(node);
    const elements = root.querySelectorAll?.(attributeNames.map((name) => `[${name}]`).join(",")) || [];
    for (const target of elements) for (const name of attributeNames) translateAttribute(target, name);
  }

  // 對照表隨程式封裝，正常情況立即取得；讀不到時維持原文，下次切換語言再試。
  function loadCatalog(name) {
    if (name === "zh-TW" || catalogs[name]) return Promise.resolve();
    if (!loading.has(name)) loading.set(name, readCatalog(name).finally(() => loading.delete(name)));
    return loading.get(name);
  }

  async function readCatalog(name) {
    const response = await fetch(`/i18n/${name}.json`);
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    catalogs[name] = await response.json();
    for (const source of Object.keys(catalogs[name])) sources.add(source);
  }

  function applyLanguage(next) {
    language = next;
    document.documentElement.lang = language;
    translateTree(document.body);
  }

  async function changeLanguage(value) {
    preference = normalizePreference(value);
    document.documentElement.dataset.uiLanguage = preference;
    const next = resolveLanguage(preference);
    const available = await loadCatalog(next).then(() => true, () => false);
    // 載入期間又切換到其他語言，以最後一次為準。
    if (next !== resolveLanguage(preference)) return false;
    applyLanguage(available ? next : "zh-TW");
    return true;
  }

  async function setLanguage(value) {
    if (!(await changeLanguage(value))) return;
    window.dispatchEvent(new CustomEvent("nr-intern-language-change", {
      detail: { preference, language },
    }));
  }

  const observer = new MutationObserver((records) => {
    for (const record of records) {
      if (record.type === "characterData") translateTextNode(record.target);
      if (record.type === "attributes") translateAttribute(record.target, record.attributeName);
      for (const node of record.addedNodes || []) translateTree(node);
    }
  });
  observer.observe(document.body, {
    subtree: true,
    childList: true,
    characterData: true,
    attributes: true,
    attributeFilter: attributeNames,
  });

  window.addEventListener("languagechange", () => {
    if (preference === "auto") void setLanguage("auto");
  });

  window.NRInternI18n = {
    // 畫面等第一次載入完成才開始建立內容，避免先出現中文。
    ready: changeLanguage(document.documentElement.dataset.uiLanguage || "auto"),
    setLanguage,
    t: (source) => translated(source),
    get preference() { return preference; },
    get language() { return language; },
    supportedPreferences: [...supportedPreferences],
  };
})();
