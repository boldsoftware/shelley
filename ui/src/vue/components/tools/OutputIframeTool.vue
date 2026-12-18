<!-- Renders output_html (and legacy output_iframe) HTML in a sandboxed
     iframe with postMessage-based library streaming (excalidraw skill).
     output_html pages are MCP Apps views (McpAppFrame.vue); output_iframe
     pages only report their height. jszip is framework-agnostic and reused
     directly.

     Preserves: .output-iframe-tool, .output-iframe-tool-header,
     .output-iframe-tool-summary, .output-iframe-tool-emoji,
     .output-iframe-tool-title, .output-iframe-tool-details,
     .output-iframe-tool-toggle, .output-iframe-tool-actions,
     .output-iframe-container, .output-iframe-wrapper,
     .output-iframe-tool-download-btn, .output-iframe-tool-open-btn,
     data-testid tool-call-completed/running, and all other classes/aria. -->
<template>
  <div
    ref="panel"
    class="output-iframe-tool"
    :class="{ 'is-pinned': pinned }"
    :data-testid="isComplete ? 'tool-call-completed' : 'tool-call-running'"
  >
    <div
      v-if="pinned"
      class="app-split-handle"
      title="Drag to resize"
      @pointerdown="($event.currentTarget as HTMLElement).setPointerCapture($event.pointerId)"
      @pointermove="resizeDock"
      @pointerup="saveDockWidth"
      @lostpointercapture="saveDockWidth"
    />
    <div class="output-iframe-tool-header" @click="!pinned && (isExpanded = !isExpanded)">
      <div class="output-iframe-tool-summary">
        <span class="output-iframe-tool-emoji" :class="{ running: isRunning }">✨</span>
        <select
          v-if="pinned && chatViews.length > 1"
          class="view-title-select"
          aria-label="Switch view"
          :value="toolUseId"
          @click.stop
          @change="switchView"
        >
          <option v-for="v in chatViews" :key="v.id" :value="v.id">{{ v.title }}</option>
        </select>
        <span v-else class="output-iframe-tool-title" :title="title">{{ title }}</span>
        <span
          v-if="version && version.total > 1"
          class="output-iframe-tool-version"
          :title="`Version ${version.version} of ${version.total} of ${version.path}`"
        >
          v{{ version.version }}<template v-if="superseded"> of {{ version.total }}</template>
        </span>
        <button
          v-if="superseded"
          class="output-iframe-tool-version-jump"
          @click.stop="jumpToLatest"
        >
          updated below ↓
        </button>
      </div>
      <div class="output-iframe-tool-actions">
        <template v-if="isComplete && !hasError && html">
          <button
          v-if="htmlViews && !pinned"
            class="output-iframe-tool-open-btn"
            :title="groupPinned ? 'Unpin app' : 'Pin latest version'"
            :aria-label="groupPinned ? 'Unpin app' : 'Pin app'"
            :aria-pressed="groupPinned"
            @click.stop="togglePin"
          >
            <svg width="16" height="16" viewBox="0 0 24 24" :fill="groupPinned ? 'currentColor' : 'none'"
              stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M7 3h10l-2 3v5l4 4H5l4-4V6zM12 15v6" />
            </svg>
          </button>
          <button
            class="output-iframe-tool-download-btn"
            :aria-label="downloadLabel"
            :title="downloadLabel"
            @click.stop="handleDownload"
          >
            <svg
              width="14"
              height="14"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
              <polyline points="7 10 12 15 17 10" />
              <line x1="12" y1="15" x2="12" y2="3" />
            </svg>
          </button>
          <button
            v-tooltip.top="'Open in new tab'"
            class="output-iframe-tool-open-btn"
            aria-label="Open in new tab"
            @click.stop="handleOpenInNewTab"
          >
            <svg
              width="14"
              height="14"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6" />
              <polyline points="15 3 21 3 21 9" />
              <line x1="10" y1="14" x2="21" y2="3" />
            </svg>
          </button>
        </template>
        <button
          v-if="pinned"
          class="output-iframe-tool-open-btn"
          title="Close view"
          aria-label="Close view"
          @click.stop="togglePin"
        >
          <svg
            width="15"
            height="15"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <line x1="18" y1="6" x2="6" y2="18" />
            <line x1="6" y1="6" x2="18" y2="18" />
          </svg>
        </button>
        <button
          v-else
          class="output-iframe-tool-toggle"
          :aria-label="isExpanded ? 'Collapse' : 'Expand'"
          :aria-expanded="isExpanded"
          @click.stop="isExpanded = !isExpanded"
        >
          <ToolChevron :expanded="isExpanded" />
        </button>
      </div>
    </div>

    <div v-if="pinned" class="view-drawer-edge" @pointerdown="startSwipe" />
    <div v-if="pinned" class="view-drawer-bar" @pointerdown="startSwipe">
      <select
        v-if="chatViews.length > 1"
        class="view-title-select"
        aria-label="Switch view"
        :value="toolUseId"
        @pointerdown.stop
        @change="switchView"
      >
        <option v-for="v in chatViews" :key="v.id" :value="v.id">{{ v.title }}</option>
      </select>
      <strong v-else class="truncate">{{ title }}</strong>
      <button type="button" aria-label="Close view" @pointerdown.stop @click="closeDrawer">×</button>
    </div>
    <small v-if="backendUnavailable" class="text-secondary">Backend unavailable · {{ superseded ? "Open the latest version" : "Imported view" }}</small>
    <div v-if="isExpanded || pinned" v-show="isExpanded" class="output-iframe-tool-details">
      <RunningToolTime v-if="isRunning" :start-time="toolInvokedAt" />
      <div
        v-if="isComplete && !hasError && htmlWithHeightReporter"
        class="output-iframe-tool-section"
      >
        <div v-if="executionTime && !pinned" class="output-iframe-tool-label">
          <span>Output:</span>
          <span class="output-iframe-tool-time">{{ executionTime }}</span>
        </div>
        <McpAppFrame
          v-if="isApp && appHtml && backendReady"
          :key="backendId"
          :html="appHtml"
          :title="title"
          sandbox="allow-scripts allow-forms allow-downloads"
          allow="clipboard-write"
          :options="appOptions"
          @load="(send) => libraryMessage().then((m) => m && send(m))"
        />
        <div v-else-if="!isApp" class="output-iframe-container">
          <iframe
            ref="iframeRef"
            :srcdoc="htmlWithHeightReporter"
            sandbox="allow-scripts allow-downloads"
            allow="clipboard-write"
            :title="title"
            class="output-iframe-wrapper"
            :style="{ height: iframeHeight + 'px' }"
            @load="sendLibraries"
          />
        </div>
      </div>

      <div v-if="isComplete && hasError" class="output-iframe-tool-section">
        <div class="output-iframe-tool-label">
          <span>Error:</span>
          <span v-if="executionTime" class="output-iframe-tool-time">{{ executionTime }}</span>
        </div>
        <pre class="output-iframe-tool-error-message">{{
          toolResult && toolResult[0]?.Text ? toolResult[0].Text : "Failed to display HTML content"
        }}</pre>
      </div>

      <div v-if="isRunning" class="output-iframe-tool-section">
        <div class="output-iframe-tool-label">Preparing HTML output...</div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, nextTick, ref, onMounted, onUnmounted, watchPostEffect } from "vue";
import JSZip from "jszip";
import type { LLMContent } from "../../../types";
import ToolChevron from "./ToolChevron.vue";
import RunningToolTime from "./RunningToolTime.vue";
import { iframeViewsKey, pinnedIframeKey, useIframeVersion } from "../../composables/iframeVersions";
import { featureFlagsLoaded, useFeatureFlag } from "../../composables/featureFlags";
import { chunkMountKey } from "../chunkMount";
import McpAppFrame from "../McpAppFrame.vue";
import { APP_BRIDGE_SOURCE } from "../../../appBridge/source";
import { prependToPage } from "../../../services/mcpAppHost";

interface EmbeddedFile {
  name: string;
  path: string;
  content: string;
  type: string;
}


const props = defineProps<{
  toolInput?: unknown;
  isRunning?: boolean;
  toolInvokedAt?: string | null;
  toolResult?: LLMContent[];
  hasError?: boolean;
  executionTime?: string;
  display?: unknown;
  toolUseId?: string;
  toolName?: string;
  /** The conversation the call belongs to, which the view's messages go to. */
  conversationId?: string;

}>();

// Script injected into iframe to report its content height
const HEIGHT_REPORTER_SCRIPT = `
<script>
(function() {
  function reportHeight() {
    var height = Math.max(
      document.body.scrollHeight,
      document.body.offsetHeight,
      document.documentElement.scrollHeight,
      document.documentElement.offsetHeight
    );
    window.parent.postMessage({ type: 'iframe-height', height: height }, '*');
  }
  if (document.readyState === 'complete') {
    reportHeight();
  } else {
    window.addEventListener('load', reportHeight);
  }
  setTimeout(reportHeight, 100);
  setTimeout(reportHeight, 500);
  window.addEventListener('resize', reportHeight);
  if (typeof MutationObserver !== 'undefined') {
    var observer = new MutationObserver(reportHeight);
    observer.observe(document.body, { childList: true, subtree: true, attributes: true });
  }
})();
<\/script>
`;

const MIN_HEIGHT = 100;
const MAX_HEIGHT = 600;

// /static/ paths the parent fetches for each named library.
const LIBRARY_PATHS: Record<string, string> = {
  excalidraw: "/static/excalidraw/skill.js",
};

// Remove injected scripts/styles from HTML to get the original version for download
function getOriginalHtml(html: string): string {
  let result = html.replace(
    /<script>\s*window\.__FILES__\s*=\s*window\.__FILES__\s*\|\|\s*\{\};[\s\S]*?<\/script>\s*/g,
    "",
  );
  result = result.replace(/<script data-libs-bootstrap="[^"]*">[\s\S]*?<\/script>\s*/g, "");
  result = result.replace(/<style data-file="[^"]*">[\s\S]*?<\/style>\s*/g, "");
  result = result.replace(/<script data-file="[^"]*">[\s\S]*?<\/script>\s*/g, "");
  result = result.replace(/<head>\s*<\/head>\s*/g, "");
  return result;
}

// Escape HTML special characters for safe embedding
function escapeHtml(str: string): string {
  return str
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

// State
const version = useIframeVersion(() => props.toolUseId);
const superseded = computed(() => !!version.value && version.value.latestId !== props.toolUseId);
const isExpanded = ref(true);
const panel = ref<HTMLElement>();
const scrim = ref<HTMLElement>();
function closeDrawer() {
  const el = panel.value;
  if (!el || !pinned.value) return;
  const duration = matchMedia("(prefers-reduced-motion: reduce)").matches ? 0 : 220;
  const options = { duration, easing: "cubic-bezier(.2,.8,.2,1)", fill: "forwards" as const };
  scrim.value?.animate({ opacity: 0 }, options);
  const slide = el.animate({ translate: "100% 0" }, options);
  slide.onfinish = () => {
    slide.cancel();
    el.style.removeProperty("translate");
    if (pinned.value) pin.value = undefined;
  };
}
function startSwipe(start: PointerEvent) {
  const el = panel.value;
  const shade = scrim.value;
  if (!el || !shade || !start.isPrimary) return;
  const handle = start.currentTarget as HTMLElement;
  handle.setPointerCapture(start.pointerId);
  const width = el.offsetWidth;
  let last = start;
  let velocity = 0;
  handle.onpointermove = event => {
    const dx = Math.max(0, event.clientX - start.clientX);
    const dt = event.timeStamp - last.timeStamp;
    if (dt > 0) velocity = (event.clientX - last.clientX) / dt;
    last = event;
    el.style.translate = `${dx}px 0`;
    shade.style.opacity = String(Math.max(0, 1 - dx / width));
  };
  handle.onlostpointercapture = () => {
    handle.onpointermove = handle.onpointerup = handle.onlostpointercapture = null;
    el.style.removeProperty("translate");
    shade.style.removeProperty("opacity");
  };
  handle.onpointerup = event => {
    const speed = event.timeStamp - last.timeStamp < 100 ? velocity : 0;
    if (Math.abs(speed) > 0.45 ? speed > 0 : event.clientX - start.clientX > width / 2) {
      handle.onlostpointercapture = handle.onpointermove = handle.onpointerup = null;
      closeDrawer();
    }
  };
}

const pin = inject(pinnedIframeKey, ref<string>());
const chatViews = inject(iframeViewsKey, computed(() => []));
const htmlViews = useFeatureFlag("html-views");
const pinnedVersion = useIframeVersion(() => pin.value);
const target = computed(() => pinnedVersion.value?.latestId ?? pin.value);
const groupPinned = computed(() => !!target.value && target.value === version.value?.latestId);
const pinned = computed(() => groupPinned.value && !superseded.value);


function resizeDock(event: PointerEvent) {
  if (!(event.currentTarget as HTMLElement).hasPointerCapture(event.pointerId)) return;
  const style = document.documentElement.style;
  if (panel.value) style.setProperty("--app-split-width", `${panel.value.getBoundingClientRect().right - event.clientX}px`);
}
function saveDockWidth() {
  if (!panel.value || !props.conversationId) return;
  const width = Math.round(panel.value.getBoundingClientRect().width);
  if (width > 0) localStorage.setItem(`shelley:view-width:${props.conversationId}`, String(width));
}

function togglePin() {
  pin.value = groupPinned.value ? undefined : version.value?.latestId;
}
function switchView(e: Event) {
  pin.value = (e.target as HTMLSelectElement).value || undefined;
}

const chunkMount = inject(chunkMountKey, null);
watchPostEffect(() => {
  if (pinned.value) isExpanded.value = true;
});

async function jumpToLatest() {
  const id = version.value?.latestId;
  if (!id) return;
  // Long conversations mount chunks lazily; make sure the target exists.
  if (chunkMount?.revealTarget({ toolUseId: id })) await nextTick();
  const anchor = document.querySelector<HTMLElement>(`[data-tool-use-id="${CSS.escape(id)}"]`);
  const el = anchor?.nextElementSibling instanceof HTMLElement ? anchor.nextElementSibling : anchor;
  if (!el) return;
  // Cards in between can change height as they mount, so jump instantly and
  // re-align once layout settles instead of trusting one smooth scroll.
  el.scrollIntoView({ block: "start" });
  window.setTimeout(() => el.isConnected && el.scrollIntoView({ block: "start" }), 300);
  window.clearTimeout(Number(el.dataset.highlightTimer));
  el.classList.remove("message-highlight");
  void el.offsetWidth;
  el.classList.add("message-highlight");
  el.dataset.highlightTimer = String(
    window.setTimeout(() => el.classList.remove("message-highlight"), 2200),
  );
}

const iframeHeight = ref(300);
const iframeRef = ref<HTMLIFrameElement | null>(null);

// Extract display data
const displayDataComputed = computed(() => {
  // First try display prop (from tool result)
  if (props.display && typeof props.display === "object" && props.display !== null) {
    const d = props.display as {
      html?: string;
      title?: string;
      filename?: string;
      files?: EmbeddedFile[];
      libraries?: string[];
    };
    return {
      html: typeof d.html === "string" ? d.html : undefined,
      title: typeof d.title === "string" ? d.title : undefined,
      filename: typeof d.filename === "string" ? d.filename : undefined,
      files: Array.isArray(d.files) ? d.files : undefined,
      libraries: Array.isArray(d.libraries) ? d.libraries : undefined,
    };
  }
  // Fall back to toolInput
  const input = props.toolInput;
  return {
    html:
      typeof input === "object" &&
      input !== null &&
      "html" in input &&
      typeof (input as { html: unknown }).html === "string"
        ? (input as { html: string }).html
        : undefined,
    title:
      typeof input === "object" &&
      input !== null &&
      "title" in input &&
      typeof (input as { title: unknown }).title === "string"
        ? (input as { title: string }).title
        : undefined,
    filename: undefined as string | undefined,
    files: undefined as EmbeddedFile[] | undefined,
    libraries: undefined as string[] | undefined,
  };
});

const title = computed(() => displayDataComputed.value.title || "HTML Output");
const html = computed(() => displayDataComputed.value.html);
const filename = computed(() => displayDataComputed.value.filename || "output.html");
const files = computed(() => displayDataComputed.value.files || []);
const libraries = computed(() => displayDataComputed.value.libraries || []);
const hasMultipleFiles = computed(() => files.value.length > 0);
const usesLibraries = computed(() => libraries.value.length > 0);

// Bootstrap script for library loading via postMessage
const libsBootstrapScript = computed(() => {
  if (!libraries.value.length) return "";
  return `<script data-libs-bootstrap="postmessage">
(function(){
  var resolveLibs, rejectLibs;
  window.__LIBS__ = new Promise(function(res, rej){ resolveLibs = res; rejectLibs = rej; });
  async function onMessage(ev){
    if (ev.source !== window.parent) return;
    if (!ev.data || ev.data.type !== 'shelley-libs') return;
    window.removeEventListener('message', onMessage);
    var out = {};
    try {
      for (var name in ev.data.libs) {
        var src = ev.data.libs[name];
        var url = URL.createObjectURL(new Blob([src], {type: 'text/javascript'}));
        try { out[name] = await import(url); }
        finally { URL.revokeObjectURL(url); }
      }
      resolveLibs(out);
    } catch (e) { rejectLibs(e); }
  }
  window.addEventListener('message', onMessage);
})();
<\/script>`;
});

const htmlWithHeightReporter = computed(() => {
  if (!html.value) return undefined;
  let out = html.value;
  const headInject = libsBootstrapScript.value;
  if (out.includes("<head>")) {
    out = out.replace("<head>", "<head>" + headInject);
  } else {
    out = headInject + out;
  }
  if (out.includes("</body>")) {
    out = out.replace("</body>", HEIGHT_REPORTER_SCRIPT + "</body>");
  } else {
    out = out + HEIGHT_REPORTER_SCRIPT;
  }
  return out;
});

// Listen for height messages from iframe
function handleMessage(event: MessageEvent) {
  if (
    event.data &&
    typeof event.data === "object" &&
    event.data.type === "iframe-height" &&
    typeof event.data.height === "number"
  ) {
    if (iframeRef.value && event.source === iframeRef.value.contentWindow) {
      const newHeight = Math.min(Math.max(event.data.height, MIN_HEIGHT), MAX_HEIGHT);
      iframeHeight.value = newHeight;
    }
  }
}

onMounted(() => {
  window.addEventListener("message", handleMessage);
});
onUnmounted(() => {
  window.removeEventListener("message", handleMessage);
});

// output_html pages are views, with the bridge (appBridge/view.ts) ahead of
// their own scripts.
const isApp = computed(() => props.toolName === "output_html");
const appHtml = computed(() => {
  if (!html.value) return undefined;
  return prependToPage(
    html.value,
    `<script data-app-bridge${backendId.value ? " data-backend" : ""}>${APP_BRIDGE_SOURCE}<\/script>` + libsBootstrapScript.value,
  );
});
const rawBackend = computed(() => props.display as { backend?: { id: string }; backend_unavailable?: boolean } | undefined);
const backendReady = computed(() => !rawBackend.value?.backend || featureFlagsLoaded.value);
const backend = computed(() => (htmlViews.value ? rawBackend.value : undefined));
const backendUnavailable = computed(() => backend.value?.backend_unavailable || (superseded.value && !!backend.value?.backend));
const backendId = computed(() => backendUnavailable.value ? undefined : backend.value?.backend?.id);
const appOptions = computed(() => ({
  backend: backendId.value,

  source: title.value,
  key: props.toolUseId ?? "",
  conversationId: props.conversationId ?? "",
  sandbox: { permissions: { clipboardWrite: {} }, csp: {} },
}));

// The libraries the page asked for, as the message its bootstrap awaits.
async function libraryMessage(): Promise<{ type: "shelley-libs"; libs: object } | null> {
  if (!libraries.value.length) return null;
  const libs: Record<string, string> = {};
  for (const name of libraries.value) {
    const libPath = LIBRARY_PATHS[name];
    if (!libPath) continue;
    try {
      const resp = await fetch(libPath, { credentials: "same-origin" });
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      libs[name] = await resp.text();
    } catch (e) {
      console.error(`${props.toolName}: failed to fetch library ${name}`, e);
    }
  }
  return { type: "shelley-libs", libs };
}

// After the legacy iframe loads, send its libraries.
function sendLibraries() {
  const win = iframeRef.value?.contentWindow;
  if (win) void libraryMessage().then((m) => m && win.postMessage(m, "*"));
}

// Fetch libraries and produce a self-contained HTML with inline base64 bootstrap
async function inlineLibrariesIntoHtml(baseHtml: string): Promise<string> {
  if (!usesLibraries.value) return baseHtml;
  const enc = new TextEncoder();
  const libsB64: Record<string, string> = {};
  for (const name of libraries.value) {
    const libPath = LIBRARY_PATHS[name];
    if (!libPath) continue;
    const resp = await fetch(libPath, { credentials: "same-origin" });
    if (!resp.ok) throw new Error(`fetch ${libPath}: HTTP ${resp.status}`);
    const text = await resp.text();
    const bytes = enc.encode(text);
    let bin = "";
    for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    libsB64[name] = btoa(bin);
  }
  const serialized = JSON.stringify(libsB64);
  const bootstrap = `<script data-libs-bootstrap="inline">
(function(){
  var libsB64 = ${serialized};
  var dec = new TextDecoder();
  window.__LIBS__ = (async function(){
    var out = {};
    for (var name in libsB64) {
      var bin = atob(libsB64[name]);
      var bytes = new Uint8Array(bin.length);
      for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      var src = dec.decode(bytes);
      var url = URL.createObjectURL(new Blob([src], {type:'text/javascript'}));
      try { out[name] = await import(url); }
      finally { URL.revokeObjectURL(url); }
    }
    return out;
  })();
})();
<\/script>`;
  if (baseHtml.includes("<head>")) {
    return baseHtml.replace("<head>", "<head>" + bootstrap);
  }
  return bootstrap + baseHtml;
}

// Open HTML in new tab with sandbox protection
async function handleOpenInNewTab(e: MouseEvent) {
  e.stopPropagation();
  if (!html.value) return;

  // Open synchronously before any await to avoid popup blocker
  const win = window.open("", "_blank");
  if (!win) return;

  const standalone = await inlineLibrariesIntoHtml(html.value);
  const escapedHtml = escapeHtml(standalone);
  const escapedTitle = escapeHtml(title.value);

  const wrapperHtml = `<!DOCTYPE html>
<html>
<head>
  <meta charset="UTF-8">
  <title>${escapedTitle}</title>
  <style>
    * { margin: 0; padding: 0; box-sizing: border-box; }
    html, body { height: 100%; background: #f5f5f5; }
    iframe { 
      width: 100%; 
      height: 100%; 
      border: none;
      background: white;
    }
  </style>
</head>
<body>
  <iframe sandbox="allow-scripts allow-downloads" allow="clipboard-write" srcdoc="${escapedHtml}"></iframe>
</body>
</html>`;

  const blob = new Blob([wrapperHtml], { type: "text/html" });
  const url = URL.createObjectURL(blob);
  win.location.href = url;
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

// Download files - single HTML or zip with all files
async function handleDownload(e: MouseEvent) {
  e.stopPropagation();
  if (!html.value) return;

  const standalone = await inlineLibrariesIntoHtml(html.value);

  if (hasMultipleFiles.value) {
    const zip = new JSZip();
    const originalHtml = getOriginalHtml(standalone);
    zip.file(filename.value, originalHtml);
    for (const file of files.value) {
      zip.file(file.path || file.name, file.content);
    }
    const zipBlob = await zip.generateAsync({ type: "blob" });
    const url = URL.createObjectURL(zipBlob);
    const a = document.createElement("a");
    a.href = url;
    const zipName = filename.value.replace(/\.[^.]+$/, "") + ".zip";
    a.download = zipName;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } else {
    const blob = new Blob([standalone], { type: "text/html" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename.value;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
}

const isComplete = computed(() => !props.isRunning && props.toolResult !== undefined);
const downloadLabel = computed(() => (hasMultipleFiles.value ? "Download ZIP" : "Download HTML"));
</script>
