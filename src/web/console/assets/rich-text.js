(() => {
  const sources = new WeakMap();
  const renderedSources = new WeakMap();
  const frames = new WeakMap();
  // 串流中的節點：已定稿區塊留在畫面上，只重畫尾端仍可能改變的區塊。
  const streams = new WeakMap();
  const bareResourcePattern = /https?:\/\/[^\s<>"'`]+|(?:[A-Za-z]:[\\/]|\\\\[^\\\s]+[\\/]|\/)[^\s<>"'`]+/gi;
  const trailingPunctuation = /[.,;:!?\)\]\}，。；：！？）】》」』]+$/u;

  function resourceDescriptor(value, encodedPath = false) {
    let target = (value || "").trim();
    // sandbox: 是模型使用的本機檔案連結前綴，不是瀏覽器可導覽的協定。
    if (/^sandbox:/i.test(target)) {
      target = target.slice("sandbox:".length);
      if (!target.startsWith("/") || target.startsWith("//")) return null;
      encodedPath = true;
    }
    if (/^https?:\/\/[^\s]+$/i.test(target)) return { kind: "url", target };
    if (encodedPath) {
      try { target = decodeURIComponent(target); } catch (_) { return null; }
    }
    if (/[\u0000-\u001f\u007f]/.test(target)) return null;
    if (/^(?:\/|[A-Za-z]:[\\/]|\\\\)[^\r\n]*$/.test(target)) return { kind: "path", target };
    return null;
  }

  function resourceAnchor(descriptor, label) {
    const anchor = document.createElement("a");
    anchor.className = "resource-link";
    anchor.dataset.resourceKind = descriptor.kind;
    anchor.dataset.resourceTarget = descriptor.target;
    anchor.href = descriptor.kind === "url" ? descriptor.target : "#";
    anchor.title = descriptor.kind === "url" ? "使用預設瀏覽器開啟" : "開啟本機路徑";
    anchor.setAttribute("aria-label", `${anchor.title}：${descriptor.target}`);
    anchor.append(label);
    return anchor;
  }

  function annotateMarkdownLinks(element) {
    for (const link of element.querySelectorAll("a[href]")) {
      const href = link.getAttribute("href") || "";
      if (href.startsWith("#")) continue;
      const descriptor = resourceDescriptor(href, true);
      if (!descriptor) {
        link.removeAttribute("href");
        continue;
      }
      link.classList.add("resource-link");
      link.dataset.resourceKind = descriptor.kind;
      link.dataset.resourceTarget = descriptor.target;
      if (descriptor.kind === "url") {
        link.title = "使用預設瀏覽器開啟";
        link.setAttribute("aria-label", `使用預設瀏覽器開啟：${descriptor.target}`);
        link.target = "_blank";
        link.rel = "noopener noreferrer";
      } else {
        link.href = "#";
        link.title = "開啟本機路徑";
        link.setAttribute("aria-label", `開啟本機路徑：${descriptor.target}`);
        link.removeAttribute("target");
        link.removeAttribute("rel");
      }
    }
  }

  function linkifyInlineCode(element) {
    for (const code of [...element.querySelectorAll("code")]) {
      if (code.closest("pre") || code.closest("a")) continue;
      const descriptor = resourceDescriptor(code.textContent);
      if (!descriptor) continue;
      code.replaceWith(resourceAnchor(descriptor, code.cloneNode(true)));
    }
  }

  function validBareResourceBoundary(value, index) {
    if (index === 0) return true;
    return /[\s\(\[\{<「『（【：:]/u.test(value[index - 1]);
  }

  function linkifyTextNode(node) {
    const value = node.nodeValue || "";
    bareResourcePattern.lastIndex = 0;
    const fragment = document.createDocumentFragment();
    let cursor = 0;
    let changed = false;
    for (let match = bareResourcePattern.exec(value); match; match = bareResourcePattern.exec(value)) {
      if (!validBareResourceBoundary(value, match.index)) continue;
      const suffix = match[0].match(trailingPunctuation)?.[0] || "";
      const candidate = suffix ? match[0].slice(0, -suffix.length) : match[0];
      const descriptor = resourceDescriptor(candidate);
      if (!descriptor) continue;
      fragment.append(value.slice(cursor, match.index));
      fragment.append(resourceAnchor(descriptor, document.createTextNode(candidate)));
      if (suffix) fragment.append(suffix);
      cursor = match.index + match[0].length;
      changed = true;
    }
    if (!changed) return;
    fragment.append(value.slice(cursor));
    node.replaceWith(fragment);
  }

  function linkifyBareResources(element) {
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const nodes = [];
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!parent || parent.closest("a, pre, code, script, style, textarea, .katex")) continue;
      nodes.push(node);
    }
    for (const node of nodes) linkifyTextNode(node);
  }

  function enhanceResources(element) {
    annotateMarkdownLinks(element);
    linkifyInlineCode(element);
    linkifyBareResources(element);
  }

  const markdownOptions = Object.freeze({ async: false, breaks: true, gfm: true });

  function rewriteSandboxLink(token) {
    // 在清理 HTML 前轉成標準路徑，避免清理器先移除未知協定的 href。
    // 只處理 Markdown 連結，不變更程式碼區塊，也不放寬協定白名單。
    if (token.type !== "link" || !/^sandbox:/i.test(token.href || "")) return;
    const descriptor = resourceDescriptor(token.href);
    if (descriptor?.kind === "path") {
      token.href = encodeURI(descriptor.target).replaceAll("#", "%23").replaceAll("?", "%3F");
    }
  }

  function sanitize(unsafeHTML) {
    return window.DOMPurify.sanitize(unsafeHTML, {
      USE_PROFILES: { html: true },
      ALLOW_ARIA_ATTR: true,
      ALLOW_DATA_ATTR: false,
      FORBID_ATTR: ["style"],
      FORBID_TAGS: ["audio", "button", "embed", "form", "iframe", "img", "input", "object", "option", "picture", "script", "select", "source", "style", "textarea", "video"],
    });
  }

  function markdownHTML(source) {
    if (typeof window.marked?.parse !== "function" || typeof window.DOMPurify?.sanitize !== "function") return null;
    try {
      return sanitize(window.marked.parse(source, { ...markdownOptions, walkTokens: rewriteSandboxLink }));
    } catch (_) {
      return null;
    }
  }

  const mathIgnoredTags = Object.freeze(["script", "noscript", "style", "textarea", "pre", "code", "option"]);
  const mathDelimiters = /\$[^$]+\$|\\[([]/;
  // 等待排版的內容；數學式引擎載入後處理完就清空。
  const awaitingMath = new Set();
  let mathLoading = null;

  // 數學式引擎載入後會一直占用記憶體，多數對話用不到，因此第一次出現數學式時才載入。
  // owner 是最後放進畫面的元素；引擎還沒載入時，載入後改為處理它。
  function renderMath(element, owner = element) {
    if (typeof window.renderMathInElement === "function") {
      typesetMath(element);
      return;
    }
    if (!containsMath(element)) return;
    awaitingMath.add(owner);
    mathLoading ||= loadMath();
  }

  function typesetMath(element) {
    window.renderMathInElement(element, {
      delimiters: [
        { left: "$$", right: "$$", display: true },
        { left: "\\[", right: "\\]", display: true },
        { left: "\\(", right: "\\)", display: false },
        { left: "$", right: "$", display: false },
      ],
      errorCallback: () => {},
      ignoredTags: [...mathIgnoredTags],
      strict: "warn",
      throwOnError: false,
      trust: false,
    });
  }

  function containsMath(element) {
    const text = element.textContent;
    if (!text.includes("$") && !text.includes("\\")) return false;
    const ignored = mathIgnoredTags.join(",");
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    let value = "";
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      // 排版時會把相鄰的文字節點視為同一段。
      value = node.previousSibling?.nodeType === Node.TEXT_NODE ? value + node.data : node.data;
      if (mathDelimiters.test(value) && !node.parentElement?.closest(ignored)) return true;
    }
    return false;
  }

  function loadScript(source) {
    return new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = source;
      script.addEventListener("load", resolve, { once: true });
      script.addEventListener("error", () => {
        script.remove();
        reject(new Error(source));
      }, { once: true });
      document.head.append(script);
    });
  }

  async function loadMath() {
    try {
      if (typeof window.katex === "undefined") await loadScript("/vendor/katex/katex.min.js");
      await loadScript("/vendor/katex/auto-render.min.js");
    } catch (_) {
      // 保留原文；之後再出現數學式時重試。已離開畫面的內容不必等。
      mathLoading = null;
      for (const element of awaitingMath) if (!element.isConnected) awaitingMath.delete(element);
      return;
    }
    const elements = [...awaitingMath];
    awaitingMath.clear();
    for (const element of elements) typesetMath(element);
    window.dispatchEvent(new CustomEvent("nr-intern-math-rendered"));
  }

  // 將還在變動的原文切成「可定稿」與「尾端」兩段；null 表示這份內容不能分段處理。
  function splitSettled(source) {
    const tokens = window.marked.lexer(source, { ...markdownOptions });
    // 連結定義會回頭改變較早的區塊。
    if (Object.keys(tokens.links || {}).length) return null;
    const blocks = [];
    let offset = 0;
    let markup = false;
    let markupStart = Infinity;
    tokens.forEach((token, index) => {
      if (token.type !== "space") {
        blocks.push({ index, offset });
        window.marked.walkTokens([token], (item) => {
          rewriteSandboxLink(item);
          // 標籤可能跨區塊影響後文（例如 <details>），<br> 則不會。
          if (item.type === "html" && !/^<br\s*\/?>$/i.test(item.raw.trim())) markup = true;
        });
        if (markup && markupStart === Infinity) markupStart = offset;
      }
      offset += token.raw.length;
    });
    // 解析器會改寫部分字元；長度對不上時無法用原文位置切割。
    if (offset !== source.length) return null;
    // 最後一個區塊還在寫，前一個區塊的結尾取決於它，兩者都不能定稿。
    // 切點之前必須有空白行：底線式標題會回頭併入前面的文字，但不會跨越空白行。
    const settled = blocks.slice(1, -1).reverse().find((block) => block.offset <= markupStart
      && /\n[ \t]*\n$/.test(source.slice(Math.max(0, block.offset - 64), block.offset))) || { index: 0, offset: 0 };
    const html = (part) => (part.length ? sanitize(window.marked.parser(part, { ...markdownOptions })) : "");
    return {
      length: settled.offset,
      settledHTML: html(tokens.slice(0, settled.index)),
      tailHTML: html(tokens.slice(settled.index)),
    };
  }

  function blockNodes(html, owner) {
    // 先在畫面外處理完連結與公式再放進畫面，只觸發一次版面更新。
    const holder = document.createElement("div");
    holder.innerHTML = html;
    enhanceResources(holder);
    renderMath(holder, owner);
    return [...holder.childNodes];
  }

  // 串流只會在後面增加內容，因此已定稿的區塊不必重新解析、清理與排版。
  // 無法分段時回傳 false，由呼叫端整份重畫。
  function renderStream(element, source) {
    if (typeof window.marked?.lexer !== "function" || typeof window.DOMPurify?.sanitize !== "function") return false;
    // 與解析器相同的換行正規化，讓原文位置可以直接切割。
    const value = source.replace(/\r\n?/g, "\n");
    let stream = streams.get(element);
    if (stream?.whole && value.startsWith(stream.settled)) return false;
    if (!stream || !value.startsWith(stream.settled) || stream.tail.some((node) => node.parentNode !== element)) {
      stream = { settled: "", html: "", tailHTML: "", tail: [], started: false, whole: false };
      streams.set(element, stream);
    }
    try {
      const rest = value.slice(stream.settled.length);
      const parts = splitSettled(rest);
      if (!parts) {
        stream.whole = true;
        return false;
      }
      const { length, settledHTML, tailHTML } = parts;
      const settledNodes = blockNodes(settledHTML, element);
      const tail = blockNodes(tailHTML, element);
      if (stream.started) {
        for (const node of stream.tail) node.remove();
        element.append(...settledNodes, ...tail);
      } else {
        element.replaceChildren(...settledNodes, ...tail);
      }
      Object.assign(stream, {
        settled: value.slice(0, stream.settled.length + length),
        html: stream.html + settledHTML,
        tailHTML,
        tail,
        started: true,
      });
      renderedSources.set(element, source);
      return true;
    } catch (_) {
      // 之後會整份重畫，不能再沿用這次的節點與結果。
      streams.delete(element);
      return false;
    }
  }

  function render(element, source) {
    if (!element) return;
    const pendingFrame = frames.get(element);
    if (pendingFrame) {
      cancelAnimationFrame(pendingFrame);
      frames.delete(element);
    }
    const stream = streams.get(element);
    streams.delete(element);
    const value = source || "";
    sources.set(element, value);
    if (!stream && renderedSources.get(element) === value) return;
    paint(element, value, stream);
  }

  function paint(element, value, stream) {
    const safeHTML = markdownHTML(value);
    if (safeHTML === null) {
      renderedSources.delete(element);
      element.textContent = value;
      enhanceResources(element);
      return;
    }
    // 收尾仍完整解析一次作為核對；與逐段結果相同就保留現有節點與使用者的選取範圍。
    const unchanged = stream?.started && !stream.whole
      && renderedSources.get(element) === value
      && stream.html + stream.tailHTML === safeHTML;
    if (!unchanged) {
      element.innerHTML = safeHTML;
      enhanceResources(element);
      renderMath(element);
    }
    renderedSources.set(element, value);
  }

  function schedule(element, source) {
    if (!element) return;
    const value = source || "";
    sources.set(element, value);
    if (renderedSources.get(element) === value) {
      if (frames.has(element)) cancelAnimationFrame(frames.get(element));
      frames.delete(element);
      return;
    }
    if (frames.has(element)) return;
    const frame = requestAnimationFrame(() => {
      frames.delete(element);
      const latest = sources.get(element) || "";
      if (renderedSources.get(element) !== latest && !renderStream(element, latest)) paint(element, latest);
    });
    frames.set(element, frame);
  }

  function source(element) {
    return sources.get(element) || "";
  }

  window.RichTextRenderer = Object.freeze({ markdownHTML, render, schedule, source });
})();
