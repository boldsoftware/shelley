<!-- Vue port of components/ConversationTOC.tsx. Status-row table-of-contents
     button + popover, backed by PrimeVue Popover (outside-click dismissal,
     Escape, viewport-aware positioning come for free — the manual
     getBoundingClientRect math and document listeners are gone). Preserves the
     toc-* class contract and the aria labels "Conversation table of contents"
     (button) and "Table of contents" (popover dialog), plus the "Jump to…"
     header. `containerRef` is passed as a plain HTMLElement (or null).

     The entry list is a plain scrollable div, NOT a PrimeVue VirtualScroller.
     Even huge conversations produce only a few hundred TOC entries, so
     virtualization buys nothing — and it cost a lot: VirtualScroller lazily
     injected three stylesheets on first open, which invalidates styles for
     the whole document (1.5s+ of recalc in a 5,000-message conversation), and
     its absolutely-positioned content div shrink-wraps the nowrap entry
     labels, forcing horizontal overflow instead of ellipsis. -->
<template>
  <button
    ref="tocButton"
    :class="`toc-button${open ? ' toc-button-open' : ''}`"
    aria-label="Conversation table of contents"
    aria-haspopup="true"
    :aria-expanded="open"
    v-tooltip.top="'Table of contents'"
    @click="togglePopover"
  >
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" class="toc-button-icon">
      <line x1="8" y1="6" x2="20" y2="6" :stroke-width="2" stroke-linecap="round" />
      <line x1="8" y1="12" x2="20" y2="12" :stroke-width="2" stroke-linecap="round" />
      <line x1="8" y1="18" x2="20" y2="18" :stroke-width="2" stroke-linecap="round" />
      <circle cx="4" cy="6" r="1.4" fill="currentColor" />
      <circle cx="4" cy="12" r="1.4" fill="currentColor" />
      <circle cx="4" cy="18" r="1.4" fill="currentColor" />
    </svg>
  </button>

  <Teleport to="body">
    <button
      v-if="open && drawerMode"
      class="toc-drawer-scrim"

      aria-label="Close conversation outline"
      @click="popoverRef?.hide()"
    />
  </Teleport>
  <Popover
    ref="popoverRef"
    :dismissable="!phraseMode"
    :pt="{
      root: {
        class: ['toc-popover', { 'toc-drawer': drawerMode, 'toc-mentions': phraseMode }],
        'aria-label': phraseMode ? phrasePopoverTitle : 'Table of contents',
      },
      content: { class: 'toc-popover-content' },
      transition: { css: !instantClose },
    }"
    @show="handleShow"
    @hide="handleHide"
  >
    <div v-if="phraseMode" class="toc-popover-header">
      <span class="toc-popover-title phrase-popover-heading" :title="phrasePopoverTitle">
        {{ phrasePopoverTitle }}
      </span>
      <button
        type="button"
        class="phrase-popover-close"
        aria-label="Close earlier mentions"
        @click="closePhrasePopover"
      >×</button>
    </div>
    <div v-else :class="drawerMode ? 'toc-drawer-close-lane' : 'toc-popover-header toc-outline-header'">
      <span v-if="!drawerMode" class="toc-popover-title">Jump to…</span>
      <button
        v-if="hasChapterTitles"
        type="button"
        class="btn-icon-sm toc-chapters-toggle"
        aria-label="Chapter titles only"
        :aria-pressed="chaptersOnly"
        v-tooltip.top="chaptersOnly ? 'Show all messages' : 'Show chapter titles only'"
        @click="chaptersOnly = !chaptersOnly"
      >
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M4 6h16M8 12h12M8 18h12" />
        </svg>
      </button>
      <button
        v-if="drawerMode"
        class="toc-drawer-close"
        aria-label="Close table of contents"
        @click="popoverRef?.hide()"
      >
        <span aria-hidden="true">×</span>
      </button>
    </div>
    <div v-if="drawerMode && !phraseMode" class="toc-drawer-context overflow-menu-panel">
      <slot name="context" :close="closeContext" />
    </div>

    <button
      v-if="drawerMode && !phraseMode"
      class="toc-drawer-jump toc-drawer-jump-top"
      @click="handleGoto({ id: 'top', kind: 'top', label: 'Top of conversation' })"
    >
      <span aria-hidden="true">↑</span> Top of conversation
    </button>
    <div
      ref="listRef"
      class="toc-popover-list"
      :class="{ 'toc-suppress-hover': suppressHover }"
      @scroll="suppressHover = true"
      @pointermove="suppressHover = false"
    >
      <p v-if="!phraseMode && chaptersError" role="alert">{{ chaptersError }}</p>
      <p v-if="!phraseMode && outlineError" role="alert">{{ outlineError }}</p>
      <p v-else-if="!phraseMode && outlineBefore != null && !outline" class="toc-entry">
        Loading outline…
      </p>
      <template v-if="phraseMode">
        <a
          v-for="entry in phraseMatches"
          :key="entry.id"
          class="toc-entry"
          :aria-current="activePhraseMatch === entry.id ? 'location' : undefined"
          :class="{ 'toc-entry-active': activePhraseMatch === entry.id }"
          :href="`/c/${encodeURIComponent(conversationId)}#${entry.id}`"
          @click="jumpToPhraseMatch($event, entry.id)"
        >
          <span class="toc-entry-label">{{ entry.label }}</span>
        </a>
      </template>
      <button
        v-for="entry in phraseMode ? [] : entries"
        :key="entry.id"
        :aria-current="activeId === entry.id ? 'location' : undefined"
        :class="`toc-entry toc-entry-${entry.kind}${entry.category ? ' toc-category-' + entry.category : ''}${activeId === entry.id ? ' toc-entry-active' : ''}`"
        @click="handleGoto(entry)"
      >
        <span
          v-if="entry.kind !== 'gen' && entry.kind !== 'chapter'"
          class="toc-entry-icon"
          aria-hidden="true"
        >
          <template v-if="entry.kind === 'top'">↑</template>
          <template v-else-if="entry.kind === 'bottom'">↓</template>
          <svg
            v-else-if="entry.kind === 'eot'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2.5"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <path d="M5 12.5l4.5 4.5L19 7.5" />
          </svg>
          <svg
            v-else-if="entry.kind === 'image'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="1.8"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <path d="M4 8h3l2-3h6l2 3h3v11H4z" />
            <circle cx="12" cy="13" r="3.5" />
          </svg>
          <svg
            v-else-if="entry.kind === 'compaction'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <path d="M12 3v6M9 6l3 3 3-3M12 21v-6M9 18l3-3 3 3M5 12h14" />
          </svg>
          <svg
            v-else-if="entry.category === 'subagent'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <path d="M13 3L5 13.5h6L10 21l8-10.5h-6z" />
          </svg>
          <svg
            v-else-if="entry.category === 'background'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2.2"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <circle cx="12" cy="12" r="7.5" />
            <path d="M12 8v4l2.5 2" />
          </svg>
          <svg
            v-else-if="entry.category === 'notice'"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2.2"
            stroke-linecap="round"
            stroke-linejoin="round"
          >
            <circle cx="12" cy="12" r="7.5" />
            <path d="M12 11v4.5" />
            <path d="M12 8h.01" stroke-width="3" />
          </svg>
          <template v-else>•</template>
        </span>
        <span v-if="entry.thumbnails?.length" class="toc-entry-thumbnail-wrap" aria-hidden="true">
          <img
            class="toc-entry-thumbnail"
            :src="entry.thumbnails[0].src"
            alt=""
            loading="lazy"
            decoding="async"
          />
          <span v-if="entry.thumbnails.length > 1" class="toc-entry-thumbnail-count">
            +{{ entry.thumbnails.length - 1 }}
          </span>
        </span>
        <span class="toc-entry-label">{{ entry.label }}</span>
      </button>
    </div>
    <button
      v-if="drawerMode && !phraseMode"
      class="toc-drawer-jump toc-drawer-jump-bottom"
      @click="handleGoto({ id: 'bottom', kind: 'bottom', label: 'End of conversation' })"
    >
      <span aria-hidden="true">↓</span> End of conversation
    </button>
  </Popover>
</template>

<script setup lang="ts">
import { useRightTocSwipe } from "../composables/rightTocSwipe";
import { llmData } from "../../utils/llmData";
import { computed, inject, nextTick, onUnmounted, ref, shallowRef, watch } from "vue";
import type { ConversationViewMode } from "../../services/settings";
import { isVisibleConversationMessage } from "../../utils/conversationView";
import { slackEventNames, slackEventOf, slackEventSummary } from "../../utils/slack";
import { excerpt } from "../../utils/slackMrkdwn";
import Popover from "primevue/popover";
import {
  compactsSomething,
  contextNudge,
  isCompactionCarried,
  isAppContext,
  type Message,
  type LLMMessage,
  type LLMContent,
} from "../../types";
import { perfCount, perfWrap } from "../../utils/perf";
import { fragmentForMessage, replaceLocationFragment } from "../../utils/locationFragment";
import { chunkMountKey } from "./chunkMount";
import { messageTOCCategory, type TOCCategory } from "../../utils/conversationTOCCategory";
import { messageSource, parseLegacyBackgroundJobNotice } from "../../utils/messageSource";
import { apiFetch } from "../../services/api";

interface TOCThumbnail {
  src: string;
  alt: string;
}

interface TOCEntry {
  id: string;
  kind: "top" | "user" | "eot" | "image" | "gen" | "compaction" | "bottom" | "chapter";
  label: string;
  category?: TOCCategory;
  messageId?: string;
  toolUseId?: string;
  sourceMessageId?: string;
  generation?: number;
  thumbnails?: TOCThumbnail[];
}

const props = defineProps<{
  messages: Message[];
  containerRef: HTMLElement | null;
  nearBottom: boolean;
  conversationId: string;
  ensureHistory?: (preserveAnchor?: boolean) => Promise<boolean>;
  outlineBefore?: number;
  viewMode: ConversationViewMode;
}>();
const emit = defineEmits<{
  (e: "scroll-bottom"): void;
  (e: "scroll-away"): void;
}>();

const open = ref(false);
const drawerMode = ref(false);
const instantClose = ref(false);
async function closeContext(instant = false) {
  instantClose.value = instant;
  if (instant) await nextTick();
  popoverRef.value?.hide();
  await nextTick();
}
const activeId = ref<string | null>(null);
const popoverRef = ref<InstanceType<typeof Popover> | null>(null);
const tocButton = ref<HTMLButtonElement | null>(null);
const phraseMode = ref(false);
const activePhraseMatch = ref("");
const phraseMatches = ref<{ id: string; label: string }[]>([]);
const matchedPhrase = ref("");
const phrasePopoverTitle = computed(() =>
  matchedPhrase.value ? `Mentions of “${matchedPhrase.value}”` : "Earlier mentions",
);

function watchPhrasePopover() {
  // Touch scroll and result jumps should not dismiss the filtered outline.
  const popover = popoverRef.value as (typeof popoverRef.value & { unbindScrollListener?: () => void });
  popover?.unbindScrollListener?.();
  document.addEventListener("click", dismissPhrasePopover, true);
}

function dismissPhrasePopover(event: MouseEvent) {
  if (!(event.target instanceof Node)) return;
  const popup = listRef.value?.closest(".toc-mentions");
  if (!popup?.contains(event.target) && !tocButton.value?.contains(event.target)) {
    popoverRef.value?.hide();
  }
}

function closePhrasePopover() {
  popoverRef.value?.hide();
  tocButton.value?.focus({ preventScroll: true });
}

function handleHide() {
  open.value = false;
  document.removeEventListener("click", dismissPhrasePopover, true);
}

function openPhraseLinks(event: MouseEvent) {
  const anchor =
    event.target instanceof Element
      ? event.target.closest<HTMLAnchorElement>(".message-agent .markdown-content a")
      : null;
  const href = anchor?.getAttribute("href") ?? "";
  if (!anchor) return;
  const sameChat = `/c/${encodeURIComponent(props.conversationId)}#`;
  const fragment = href.slice(sameChat.length);
  if (href.startsWith(sameChat) && /^m-[a-zA-Z0-9]{8}$/.test(fragment)) {
    jumpToPhraseMatch(event, fragment);
    return;
  }
  const [matchFragment, query] = href.split("?", 2);
  if (!/^#phrase-links(?:-m-[a-zA-Z0-9]{8}){2,8}$/.test(matchFragment)) return;
  event.preventDefault();
  event.stopPropagation();
  const ids = matchFragment.slice("#phrase-links-".length).match(/m-[a-zA-Z0-9]{8}/g)!;
  matchedPhrase.value = new URLSearchParams(query).get("q") ?? "";
  const messages = new Map(
    props.messages.map((message) => [fragmentForMessage(message.message_id), message]),
  );
  phraseMatches.value = ids.map((id, index) => {
    const message = messages.get(id);
    const author = message?.type === "user" ? "You" : "Agent";
    const snippet = message && extractMessageLabel(message, 100);
    return { id, label: snippet ? `${author}: ${snippet}` : `Earlier match ${index + 1}` };
  });
  phraseMode.value = true;
  activePhraseMatch.value = "";
  drawerMode.value = false;
  if (open.value) watchPhrasePopover();
  else if (tocButton.value) popoverRef.value?.show(event, tocButton.value);
}

function jumpToPhraseMatch(event: MouseEvent, fragment: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  activePhraseMatch.value = fragment;
  replaceLocationFragment(fragment);
  cancelFragmentNavigation();
  resolveFragmentWithRetry();
}

defineExpose({ openPhraseLinks });

function togglePopover(event: Event) {
  if (open.value && phraseMode.value) {
    closePhrasePopover();
    return;
  }
  phraseMode.value = false;
  drawerMode.value = false;
  instantClose.value = false;
  popoverRef.value?.toggle(event);
}
useRightTocSwipe(
  () => open.value && drawerMode.value,
  (event, target) => {
    if (open.value && phraseMode.value) return;
    phraseMode.value = false;
    drawerMode.value = true;
    popoverRef.value?.show(event, target);
  },
  () => popoverRef.value?.hide(),
);
watch(() => props.conversationId, () => popoverRef.value?.hide());
const listRef = ref<HTMLElement | null>(null);
const suppressHover = ref(false);
const renderedThumbnails = ref<Map<string, TOCThumbnail[]>>(new Map());
const chapters = ref<{ title: string; message_id: string }[]>([]);
const chaptersError = ref("");
const chaptersOnly = ref(false);

// Keep excerpts out of the transcript and its cache. As pages arrive, the
// real rows replace any overlapping excerpts, even during the request.
const outline = shallowRef<{ before: number; messages: Message[] }>();
const outlineError = ref("");
const outlineMessages = computed(() => {
  const before = props.outlineBefore;
  if (before == null || !outline.value) return props.messages;
  return outline.value.messages
    .filter(m => m.sequence_id < before && isVisibleConversationMessage(m, props.viewMode))
    .concat(props.messages);
});

watch(
  [() => props.conversationId, () => open.value && !phraseMode.value, () => props.outlineBefore],
  async ([id, enabled, before], [previousId], cleanup) => {
    if (id !== previousId || before == null || (outline.value && before > outline.value.before)) {
      outline.value = undefined;
    }
    outlineError.value = "";
    if (!enabled || before == null || outline.value) return;
    const controller = new AbortController();
    cleanup(() => controller.abort());
    try {
      const response = await apiFetch(
        `/api/conversation/${encodeURIComponent(id)}/outline?before_sequence_id=${before}`,
        "Failed to load outline",
        { signal: controller.signal },
      );
      const data = await response.json();
      if (controller.signal.aborted) return;
      outline.value = { before, messages: data.messages };
      await nextTick();
      if (!controller.signal.aborted) positionOpenList();
    } catch (error) {
      if (!controller.signal.aborted) outlineError.value = String(error);
    }
  },
);

async function loadChapters() {
  const id = props.conversationId;
  try {
    const response = await apiFetch(
      `/api/conversation/${encodeURIComponent(id)}/themes`,
      "Failed to load chapters",
    );
    const themes = await response.json();
    if (id !== props.conversationId) return;
    chapters.value = themes.chapters;

    chaptersError.value = "";
  } catch (error) {
    if (id !== props.conversationId) return;
    chaptersError.value = error instanceof Error ? error.message : String(error);
  }
}

function onChaptersUpdated(event: Event) {
  if (open.value && (event as CustomEvent<string>).detail === props.conversationId)
    void loadChapters();
}

watch(
  () => props.conversationId,
  () => {
    chapters.value = [];

    chaptersError.value = "";
    if (open.value) void loadChapters();
  },
);

function extractMessageLabel(message: Message, maxLen = 70): string {
  const slack = slackEventOf(message);
  if (slack) return excerpt(slackEventSummary(slack, slackEventNames(slack)), maxLen);
  const llm = llmData(message);
  if (!llm?.Content) return "";
  const parts: string[] = [];
  for (const c of llm.Content as LLMContent[]) {
    if (c.Type === 2 && c.Text && !isAppContext(c)) parts.push(c.Text);
  }
  let s = parts.join(" ").replace(/\s+/g, " ").trim();
  s = tidyLabel(s).replace(/^[#>*\-`\s]+/, "");
  if (s.length > maxLen) s = s.slice(0, maxLen - 1) + "…";
  return s;
}

function fragmentForToolUse(toolUseId: string): string {
  const short = toolUseId.replace(/[^a-zA-Z0-9]/g, "").slice(0, 8);
  return `t-${short}`;
}

function targetKey(kind: "message" | "tool", id: string): string {
  return `${kind}:${id}`;
}

function thumbnailsIn(root: Element): TOCThumbnail[] {
  const seen = new Set<string>();
  const thumbnails: TOCThumbnail[] = [];
  for (const img of root.querySelectorAll("img")) {
    const src = img.getAttribute("src") || img.currentSrc;
    if (!src || seen.has(src)) continue;
    seen.add(src);
    thumbnails.push({ src, alt: img.getAttribute("alt")?.trim() || "" });
  }
  return thumbnails;
}

function collectRenderedThumbnails(container: HTMLElement): Map<string, TOCThumbnail[]> {
  const result = new Map<string, TOCThumbnail[]>();
  for (const message of container.querySelectorAll<HTMLElement>("[data-message-id]")) {
    const id = message.dataset.messageId;
    if (!id) continue;
    const thumbnails = thumbnailsIn(message);
    if (thumbnails.length) result.set(targetKey("message", id), thumbnails);
  }
  for (const anchor of container.querySelectorAll<HTMLElement>("[data-tool-use-id]")) {
    const id = anchor.dataset.toolUseId;
    const tool = anchor.nextElementSibling;
    if (!id || !tool) continue;
    result.set(targetKey("tool", id), thumbnailsIn(tool));
  }
  return result;
}

function refreshRenderedThumbnails() {
  renderedThumbnails.value = props.containerRef
    ? collectRenderedThumbnails(props.containerRef)
    : new Map();
}

// Strip markdown and upload paths so labels read as plain text.
function tidyLabel(s: string): string {
  return s
    .replace(/(?<!!)\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\*\*(\S.*?)\*\*/g, "$1")
    .replace(/`([^`]+)`/g, "$1")
    .replace(
      /\[?\/tmp\/shelley-uploads\/([^\]]+?)(?:_[0-9a-f]{16})?\.(?:png|jpe?g|gif|webp)\]?/gi,
      "$1",
    )
    .replace(
      /Screenshot \d{4}-\d\d-\d\d at (\d+)\.(\d+)\.\d+[_\s]?(AM|PM)/g,
      (_m, h, m, ap) => `Screenshot ${h === "0" ? "12" : h}:${m} ${ap}`,
    )
    .replace(/^Image: /, "")
    .trim();
}

// A finished background job reads as its command; stops, failures and losses
// say so.
function backgroundJobLabel(message: Message, content: LLMContent[]): string | null {
  const source = messageSource(message.user_data);
  if (!source || !("backgroundJobId" in source)) return null;
  const text = content.map((c) => (c.Type === 2 && c.Text) || "").join("\n");
  const outcome = source.outcome ?? parseLegacyBackgroundJobNotice(text, source.backgroundJobId);
  if (!outcome) return null;
  const command = outcome.command.trim().split("\n")[0];
  if (outcome.stoppedByUser) return `${command} · stopped`;
  if (outcome.exitCode === null) return `${command} · lost`;
  return outcome.exitCode === 0 ? command : `${command} · exit ${outcome.exitCode}`;
}

function imageLabel(thumbnails: TOCThumbnail[], fallback: string): string {
  const alt = thumbnails.find((thumbnail) => thumbnail.alt)?.alt;
  return tidyLabel(alt || fallback);
}

function record(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : null;
}

function stringField(value: unknown, field: string): string {
  const object = record(value);
  return object && typeof object[field] === "string" ? object[field] : "";
}

function browserAction(input: unknown): string {
  return stringField(input, "action");
}

function isImageTool(toolUse: LLMContent): boolean {
  if (toolUse.ToolName === "browser") return browserAction(toolUse.ToolInput) === "screenshot";
  return (
    toolUse.ToolName === "screenshot" ||
    toolUse.ToolName === "browser_take_screenshot" ||
    toolUse.ToolName === "read_image" ||
    toolUse.ToolName === "llm_one_shot"
  );
}

function fallbackToolThumbnails(toolUse: LLMContent, toolResult?: LLMContent): TOCThumbnail[] {
  if (!toolResult || !isImageTool(toolUse)) return [];
  const display = record(toolResult.Display);
  const displayPath = stringField(display, "path");
  const inputPath = stringField(toolUse.ToolInput, "path");
  const screenshotName =
    displayPath ||
    inputPath ||
    stringField(toolUse.ToolInput, "id") ||
    stringField(toolUse.ToolInput, "selector") ||
    "screenshot";
  const alt =
    toolUse.ToolName === "read_image"
      ? `Image: ${displayPath || inputPath || "image"}`
      : `Screenshot: ${screenshotName}`;
  const thumbnails: TOCThumbnail[] = [];

  for (const result of toolResult.ToolResult || []) {
    if (result.DisplayImageURL) {
      thumbnails.push({ src: result.DisplayImageURL, alt });
    }
  }

  if (toolUse.ToolName === "llm_one_shot") {
    const images = display?.images;
    if (Array.isArray(images)) {
      for (const image of images) {
        const src = stringField(image, "url");
        if (!src) continue;
        const path = stringField(image, "path");
        thumbnails.push({ src, alt: `Image: ${path || "attachment"}` });
      }
    }
  } else if (thumbnails.length === 0) {
    const src = stringField(display, "url");
    if (src) thumbnails.push({ src, alt });
  }

  const seen = new Set<string>();
  return thumbnails.filter((thumbnail) => {
    if (seen.has(thumbnail.src)) return false;
    seen.add(thumbnail.src);
    return true;
  });
}

function buildEntries(
  messages: Message[],
  thumbnailsByTarget: Map<string, TOCThumbnail[]>,
  chapters: { title: string; message_id: string }[],
): TOCEntry[] {
  const entries: TOCEntry[] = [];
  const chaptersByMessageId = new Map(chapters.map((chapter) => [chapter.message_id, chapter]));
  entries.push({ id: "top", kind: "top", label: "Top of conversation" });

  const toolResultsById = new Map<string, LLMContent>();
  for (const message of messages) {
    for (const content of llmData(message)?.Content || []) {
      if ((content.Type === 6 || content.Type === 8) && content.ToolUseID) {
        toolResultsById.set(content.ToolUseID, content);
      }
    }
  }

  let prevGen: number | null = null;
  for (const m of messages) {
    if (m.generation !== prevGen) {
      if (prevGen !== null) {
        entries.push({
          id: `gen-${m.generation}`,
          kind: "gen",
          label: `New generation (${m.generation})`,
          generation: m.generation,
        });
      }
      prevGen = m.generation;
    }

    const chapter = chaptersByMessageId.get(m.message_id);
    if (chapter) {
      entries.push({
        id: `chapter-${m.message_id}`,
        kind: "chapter",
        label: chapter.title,
        messageId: m.message_id,
      });
    }

    if (m.type === "inplacecompaction") {
      // A skip compacts nothing; it is not a landmark.
      if (!compactsSomething(m)) continue;
      entries.push({
        id: fragmentForMessage(m.message_id),
        kind: "compaction",
        label: "Compacted context",
        messageId: m.message_id,
        sourceMessageId: m.message_id,
      });
      continue;
    }
    if (contextNudge(m)) continue;

    const llm = llmData(m);
    const content = (llm?.Content || []) as LLMContent[];
    const messageThumbnails = thumbnailsByTarget.get(targetKey("message", m.message_id)) || [];
    const text = extractMessageLabel(m);
    const onlyToolResults =
      content.length > 0 && content.every((c) => c.Type === 6 || c.Type === 4);
    let hasMessageEntry = false;

    if (m.type === "user" && !onlyToolResults && text) {
      entries.push({
        id: fragmentForMessage(m.message_id),
        kind: "user",
        category: messageTOCCategory(m),
        label: backgroundJobLabel(m, content) ?? text,
        messageId: m.message_id,
        sourceMessageId: m.message_id,
        thumbnails: messageThumbnails,
      });
      hasMessageEntry = true;
    } else if (m.type === "agent" && m.end_of_turn && text) {
      entries.push({
        id: fragmentForMessage(m.message_id),
        kind: "eot",
        label: text,
        messageId: m.message_id,
        sourceMessageId: m.message_id,
        thumbnails: messageThumbnails,
      });
      hasMessageEntry = true;
    }

    if (!hasMessageEntry && messageThumbnails.length) {
      entries.push({
        id: fragmentForMessage(m.message_id),
        kind: "image",
        label: imageLabel(messageThumbnails, text || "Image"),
        messageId: m.message_id,
        sourceMessageId: m.message_id,
        thumbnails: messageThumbnails,
      });
    }

    // Compaction-carried copies preserve tool-use IDs. The original occurrence
    // already owns the TOC entry and hash; adding the replay would duplicate both.
    if (isCompactionCarried(m)) continue;
    for (const item of content) {
      if ((item.Type !== 5 && item.Type !== 7) || !item.ID) continue;
      const renderedToolThumbnails = thumbnailsByTarget.get(targetKey("tool", item.ID));
      if (!renderedToolThumbnails) continue;
      const toolThumbnails = renderedToolThumbnails.length
        ? renderedToolThumbnails
        : fallbackToolThumbnails(item, toolResultsById.get(item.ID));
      if (!toolThumbnails.length) continue;
      entries.push({
        id: fragmentForToolUse(item.ID),
        kind: "image",
        label: imageLabel(toolThumbnails, "Image"),
        toolUseId: item.ID,
        sourceMessageId: m.message_id,
        thumbnails: toolThumbnails,
      });
    }
  }

  entries.push({ id: "bottom", kind: "bottom", label: "End of conversation" });
  return entries;
}

function findMessageElement(container: HTMLElement, messageId: string): HTMLElement | null {
  return container.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(messageId)}"]`);
}

function findToolElement(container: HTMLElement, toolUseId: string): HTMLElement | null {
  const anchor = container.querySelector<HTMLElement>(
    `[data-tool-use-id="${CSS.escape(toolUseId)}"]`,
  );
  return anchor?.nextElementSibling instanceof HTMLElement ? anchor.nextElementSibling : anchor;
}

function findElementByFragment(container: HTMLElement, fragment: string): HTMLElement | null {
  if (!isValidFragment(fragment)) return null;
  const isMessage = fragment.startsWith("m-");
  const isTool = fragment.startsWith("t-");
  const short = fragment.slice(2);
  const attr = isMessage ? "data-message-id" : "data-tool-use-id";
  const all = container.querySelectorAll<HTMLElement>(`[${attr}]`);
  for (const anchor of all) {
    const id = anchor.getAttribute(attr) || "";
    const norm = id.replace(/[^a-zA-Z0-9]/g, "");
    if (!norm.startsWith(short)) continue;
    if (isTool && anchor.nextElementSibling instanceof HTMLElement) {
      return anchor.nextElementSibling;
    }
    return anchor;
  }
  return null;
}

function flash(el: HTMLElement) {
  clearTimeout(Number(el.dataset.highlightTimer));
  el.classList.remove("message-highlight");
  void el.offsetWidth;
  el.classList.add("message-highlight");
  el.dataset.highlightTimer = String(window.setTimeout(() => el.classList.remove("message-highlight"), 2200));
}

let pendingFlash = 0;
onUnmounted(() => cancelAnimationFrame(pendingFlash));

function highlight(el: HTMLElement) {
  cancelAnimationFrame(pendingFlash);
  const container = props.containerRef;
  if (!props.ensureHistory || !container) return flash(el);
  const id = el.dataset.messageId;
  const start = performance.now();
  let stableSince = start;
  let lastTop: number | undefined;
  // A jump can mount a placeholder first. Wait until the destination is
  // visible and stationary so the flash isn't spent during the scroll.
  function frame(now: number) {
    if (now - start > 4000 || !container || container !== props.containerRef) return;
    if (!el.isConnected && id) el = findMessageElement(container, id) ?? el;
    const rect = el.getBoundingClientRect();
    const viewport = container.getBoundingClientRect();
    if (!rect.height || rect.bottom <= viewport.top || rect.top >= viewport.bottom || rect.top !== lastTop) {
      stableSince = now;
    }
    lastTop = rect.top;
    if (now - stableSince >= 120) flash(el);
    else pendingFlash = requestAnimationFrame(frame);
  }
  pendingFlash = requestAnimationFrame(frame);
}

function toolUseIdForElement(el: HTMLElement): string | null {
  if (el.dataset.toolUseId) return el.dataset.toolUseId;
  const anchor = el.previousElementSibling;
  return anchor instanceof HTMLElement ? anchor.dataset.toolUseId || null : null;
}

function highlightTool(container: HTMLElement, toolUseId: string, el: HTMLElement) {
  highlight(el);
  if (!el.classList.contains("tool-card-mount-placeholder")) return;

  let tries = 0;
  const requery = () => {
    const current = findToolElement(container, toolUseId);
    if (current && current !== el && !current.classList.contains("tool-card-mount-placeholder")) {
      highlight(current);
      return;
    }
    if (++tries < 40) window.setTimeout(requery, 100);
  };
  requery();
}

// Defined in <script setup> (uses local helpers). Not exported: <script setup>
// cannot contain ES module exports, and nothing imports this symbol. The React
// module exported it for parity but only used it internally, as we do here.
function scrollToFragment(container: HTMLElement, fragment: string): boolean {
  const el = findElementByFragment(container, fragment);
  if (!el) {
    // Tail-first mounting may not have reached the target's chunk yet. Ask
    // for it; the caller's retry loop re-queries after the mount lands.
    chunkMount?.revealTarget({ fragment });
    return false;
  }
  emit("scroll-away");
  el.scrollIntoView({
    behavior: fragment.startsWith("m-")
      ? "instant"
      : el.classList.contains("tool-card-mount-placeholder")
        ? "auto"
        : "smooth",
    block: "start",
  });
  const toolUseId = fragment.startsWith("t-") ? toolUseIdForElement(el) : null;
  if (toolUseId) highlightTool(container, toolUseId, el);
  else highlight(el);
  return true;
}

const allEntries = computed(
  perfWrap("toc.buildEntries", () =>
    buildEntries(outlineMessages.value, renderedThumbnails.value, chapters.value),
  ),
);
const hasChapterTitles = computed(() => allEntries.value.some(entry => entry.kind === "chapter"));
const entries = computed(() => chaptersOnly.value && hasChapterTitles.value
  ? allEntries.value.filter(entry => entry.kind === "chapter" || entry.kind === "top" || entry.kind === "bottom")
  : allEntries.value);
const activeEntryByMessageId = computed(() => {
  const entriesBySourceMessageId = new Map<string, TOCEntry[]>();
  for (const entry of entries.value) {
    const sourceId = chaptersOnly.value && hasChapterTitles.value ? entry.messageId : entry.sourceMessageId;
    if (!sourceId) continue;
    const sourceEntries = entriesBySourceMessageId.get(sourceId) || [];
    sourceEntries.push(entry);
    entriesBySourceMessageId.set(sourceId, sourceEntries);
  }

  const result = new Map<string, string>();
  let active = "top";
  for (const message of outlineMessages.value) {
    const sourceEntries = entriesBySourceMessageId.get(message.message_id) || [];
    const messageEntry = sourceEntries.find((entry) => entry.messageId === message.message_id);
    if (messageEntry) active = messageEntry.id;
    result.set(message.message_id, active);
    for (const entry of sourceEntries) {
      if (entry.toolUseId) active = entry.id;
    }
  }
  return result;
});
const activeEntryByToolUseId = computed(() => {
  const result = new Map<string, string>();
  for (const entry of entries.value) {
    if (entry.toolUseId) result.set(entry.toolUseId, entry.id);
  }
  return result;
});

function positionOpenList() {
  const list = listRef.value;
  if (!list || phraseMode.value) return;
  if (activeId.value === "bottom") {
    list.scrollTop = list.scrollHeight;
    return;
  }
  const el = list.querySelector<HTMLElement>(".toc-entry-active");
  if (!el || activeId.value === "top") {
    list.scrollTop = 0;
    return;
  }
  const row = el.getBoundingClientRect();
  const viewport = list.getBoundingClientRect();
  list.scrollTop += row.top - viewport.top - (viewport.height - row.height) / 2;
}

watch(chaptersOnly, positionOpenList, { flush: "post" });
watch(activeId, () => {
  const list = listRef.value;
  if (!list || phraseMode.value) return;
  const el = list.querySelector<HTMLElement>(".toc-entry-active");
  if (!el) return;
  if (activeId.value === "top" || activeId.value === "bottom") {
    list.scrollTop = activeId.value === "top" ? 0 : list.scrollHeight;
    return;
  }
  const row = el.getBoundingClientRect();
  const view = list.getBoundingClientRect();
  const margin = Math.max(0, view.height / 2 - row.height * 1.5);
  if (row.top < view.top + margin) {
    list.scrollTop += row.top - view.top - margin;
  } else if (row.bottom > view.bottom - margin) {
    list.scrollTop += row.bottom - view.bottom + margin;
  }
}, { flush: "post" });

async function handleShow() {

  instantClose.value = false;
  open.value = true;
  if (phraseMode.value) {
    watchPhrasePopover();
    return;
  }

  refreshRenderedThumbnails();
  const chaptersLoaded = loadChapters();
  await nextTick();
  positionOpenList();
  await chaptersLoaded;
  await nextTick();
  if (open.value) positionOpenList();
}

interface TOCTarget {
  messageId?: string;
  toolUseId?: string;
}

function targetAtCutoff(container: HTMLElement): TOCTarget | null {
  const rect = container.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  const cutoff = Math.min(rect.bottom - 1, rect.top + 80);
  // Look through the popover and drawer scrim, including when chapters arrive.
  for (const offset of [0, -8, 8, -24, 24]) {
    let toolUseId: string | undefined;
    for (const el of document.elementsFromPoint(x, cutoff + offset)) {
      if (!(el instanceof HTMLElement) || !container.contains(el)) continue;
      if (el.dataset.messageId) return { messageId: el.dataset.messageId, toolUseId };
      const previous = el.previousElementSibling;
      if (previous instanceof HTMLElement) toolUseId ??= previous.dataset.toolUseId;
    }
    if (toolUseId) return { toolUseId };
  }
  return null;
}

// Active-entry tracking on scroll.
let scrollContainer: HTMLElement | null = null;
let scrollHandler: (() => void) | null = null;
let scrollFrame: number | undefined;

function attachScroll() {
  detachScroll();
  const container = props.containerRef;
  if (!container) return;
  const update = () => {
    perfCount("toc.scrollUpdate");
    if (props.nearBottom) {
      activeId.value = "bottom";
      return;
    }
    if (container.scrollTop <= 40) {
      activeId.value = "top";
      return;
    }

    const target = targetAtCutoff(container);
    activeId.value =
      (target?.toolUseId && activeEntryByToolUseId.value.get(target.toolUseId)) ||
      (target?.messageId && activeEntryByMessageId.value.get(target.messageId)) ||
      activeId.value;
  };
  update();
  scrollHandler = () => {
    if (scrollFrame !== undefined) return;
    scrollFrame = requestAnimationFrame(() => {
      scrollFrame = undefined;
      update();
    });
  };
  container.addEventListener("scroll", scrollHandler, { passive: true });
  scrollContainer = container;
}

function detachScroll() {
  if (scrollContainer && scrollHandler) {
    scrollContainer.removeEventListener("scroll", scrollHandler);
  }
  if (scrollFrame !== undefined) cancelAnimationFrame(scrollFrame);
  scrollFrame = undefined;
  scrollContainer = null;
  scrollHandler = null;
}

// Only an open list shows the active entry, so track it only then: reading
// entries while closed would build the whole TOC on every conversation open.
watch(
  [() => props.containerRef, () => open.value && entries.value, () => props.nearBottom],
  () => (open.value ? attachScroll() : detachScroll()),
  { immediate: true },
);

watch([() => props.messages.length, () => props.containerRef], () => {
  if (open.value) nextTick(refreshRenderedThumbnails);
});

const chunkMount = inject(chunkMountKey, null);

/** Mount the target's chunk (tail-first rendering) before a DOM query for
 * it. Resolves after Vue patched the mount in, so the query will see it. */
async function ensureTargetMounted(target: {
  messageId?: string;
  toolUseId?: string;
}): Promise<void> {
  if (chunkMount?.revealTarget(target)) await nextTick();
}

async function handleGoto(entry: TOCEntry) {
  const container = props.containerRef;
  if (!container) return;
  cancelFragmentNavigation();
  const navigation = syncFragmentNavigation();
  navigation.resolved = true;
  if (entry.kind === "bottom") {
    if (!props.nearBottom) emit("scroll-bottom");
    replaceFragment("");
    return;
  }
  const neededHistory = props.outlineBefore != null && (
    entry.kind === "top" ||
    (entry.kind === "gen" && !props.messages.some(m => m.generation < entry.generation!)) ||
    (entry.messageId && !props.messages.some(m => m.message_id === entry.messageId))
  );
  if (neededHistory) {
    if (!(await props.ensureHistory?.(false)) || !isCurrentNavigation(navigation)) return;
  }
  emit("scroll-away");
  // Smooth scroll across far off-screen content-visibility/PendingChunk regions
  // gets cancelled by layout height clamps; smooth-scroll only nearby cached jumps.
  const canSmooth =
    !neededHistory &&
    !(!!chunkMount && chunkMount.floor.value > 0 && chunkMount.sweptTop.value < chunkMount.floor.value);
  const smoothRange = props.ensureHistory ? container.clientHeight : 0;
  const behaviorFor = (el: HTMLElement): ScrollBehavior =>
    !props.ensureHistory || (canSmooth && Math.abs(el.getBoundingClientRect().top - container.getBoundingClientRect().top) <= smoothRange)
      ? "smooth"
      : "instant";
  if (entry.kind === "top") {
    container.scrollTo({
      top: 0,
      behavior: !props.ensureHistory || (canSmooth && container.scrollTop <= smoothRange) ? "smooth" : "instant",
    });
    replaceFragment("");
    return;
  }
  if (entry.kind === "gen") {
    const target = props.messages.find((m) => m.generation === entry.generation);
    if (target) {
      await ensureTargetMounted({ messageId: target.message_id });
      if (!isCurrentNavigation(navigation)) return;
      const el = findMessageElement(container, target.message_id);
      if (el) {
        el.scrollIntoView({ behavior: behaviorFor(el), block: "start" });
        highlight(el);

      }
    }
    return;
  }
  if (entry.toolUseId) {
    const toolUseId = entry.toolUseId;
    await ensureTargetMounted({ toolUseId });
    if (!isCurrentNavigation(navigation)) return;
    const el = findToolElement(container, toolUseId);
    if (!el) return;
    el.scrollIntoView({
      behavior: el.classList.contains("tool-card-mount-placeholder") ? "auto" : behaviorFor(el),
      block: "start",
    });
    highlightTool(container, toolUseId, el);
    replaceFragment(entry.id);
    return;
  }
  if (!entry.messageId) return;
  const messageId = entry.messageId;
  await ensureTargetMounted({ messageId });
  if (!isCurrentNavigation(navigation)) return;
  const el = findMessageElement(container, messageId);
  if (!el) return;
  // Mounting creates the rows, but content-visibility can still leave their
  // chunk at its estimated height. Lay out the destination for the jump.
  const chunk = el.closest<HTMLElement>(".messages-chunk:not(.messages-chunk--live)");
  if (chunk) {
    chunk.style.contentVisibility = "visible";
    // Keep it visible through one layout so the browser remembers its height.
    requestAnimationFrame(() =>
      requestAnimationFrame(() => chunk.style.removeProperty("content-visibility")),
    );
  }
  el.scrollIntoView({
    behavior: entry.kind === "chapter" ? "instant" : behaviorFor(el),
    block: "start",
  });
  highlight(el);
  replaceFragment(fragmentForMessage(messageId));
}

// A navigation owns at most one retry chain. Message arrivals can restart an
// exhausted (unresolved) chain, but must never replay a successful jump.
interface FragmentNavigation {
  conversationId: string;
  fragment: string;
  container: HTMLElement | null;
  resolved: boolean;
  requestedHistory?: boolean;
}
let fragmentNavigation: FragmentNavigation | null = null;
let fragmentRetry: number | null = null;

function isValidFragment(fragment: string): boolean {
  return /^(m|t)-[a-zA-Z0-9]+$/.test(fragment);
}

function cancelFragmentNavigation() {
  if (fragmentRetry !== null) window.clearTimeout(fragmentRetry);
  fragmentRetry = null;
  fragmentNavigation = null;
}

function isCurrentNavigation(navigation: FragmentNavigation): boolean {
  return (
    fragmentNavigation === navigation &&
    navigation.conversationId === props.conversationId &&
    navigation.fragment === window.location.hash.slice(1) &&
    navigation.container === props.containerRef
  );
}

function syncFragmentNavigation(): FragmentNavigation {
  if (!fragmentNavigation || !isCurrentNavigation(fragmentNavigation)) {
    cancelFragmentNavigation();
    fragmentNavigation = {
      conversationId: props.conversationId,
      fragment: window.location.hash.slice(1),
      container: props.containerRef,
      resolved: false,
    };
  }
  return fragmentNavigation;
}

function replaceFragment(fragment: string) {
  cancelFragmentNavigation();
  replaceLocationFragment(fragment);
  // replaceState does not emit hashchange; the direct TOC jump already landed.
  syncFragmentNavigation().resolved = true;
}

function resolveFragmentWithRetry() {
  const navigation = syncFragmentNavigation();
  const { container, fragment } = navigation;
  if (!container || !isValidFragment(fragment) || navigation.resolved || fragmentRetry !== null) {
    return;
  }
  let tries = 0;
  const tryScroll = () => {
    if (!isCurrentNavigation(navigation)) return;
    fragmentRetry = null;
    if (navigation.resolved) return;
    if (scrollToFragment(container, fragment)) {
      navigation.resolved = true;
      return;
    }
    // Allow a mounted chunk to render before escalating to one full fetch.
    if (tries > 0 && props.outlineBefore != null && !navigation.requestedHistory) {
      navigation.requestedHistory = true;
      void props.ensureHistory?.(false);
    }
    if (++tries < 10) fragmentRetry = window.setTimeout(tryScroll, 100);
  };
  tryScroll();
}

watch(
  [() => props.conversationId, () => props.containerRef, () => props.messages.length],
  resolveFragmentWithRetry,
  { immediate: true, flush: "post" },
);

// Router navigations (chapter links) pushState without a hashchange, so listen
// for popstate too. Both go straight to the resolver: it already restarts on a
// changed conversation, container or fragment, and keeping the navigation it
// owns is what stops a repeated event from replaying a jump that already landed.
window.addEventListener("popstate", resolveFragmentWithRetry);
window.addEventListener("hashchange", resolveFragmentWithRetry);
window.addEventListener("shelley-chapters-updated", onChaptersUpdated);

onUnmounted(() => {
  document.removeEventListener("click", dismissPhrasePopover, true);
  cancelFragmentNavigation();
  detachScroll();
  window.removeEventListener("popstate", resolveFragmentWithRetry);
  window.removeEventListener("hashchange", resolveFragmentWithRetry);
  window.removeEventListener("shelley-chapters-updated", onChaptersUpdated);
});
</script>

<style>
.toc-outline-header {
  align-items: center;
  padding-block: 4px;
}
.toc-chapters-toggle {
  align-self: center;
}
.toc-chapters-toggle[aria-pressed="true"] {
  background: var(--bg-hover);
  color: var(--text-primary);

}
.phrase-popover-close {
  border: 0;
  border-radius: 0.25rem;
  padding: 0 0.375rem;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  font-size: 1.125rem;
  line-height: 1;
}
.phrase-popover-close:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}
.toc-mentions .toc-entry {
  text-decoration: none;
}
.phrase-popover-heading {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.toc-mentions .toc-popover-header {
  align-items: center;
  gap: 0.25rem;
  padding-block: 0.25rem;
}
@media (pointer: coarse) {
  .message-agent .markdown-content a:is([href^="#phrase-links-"], [href^="/c/"][href*="#m-"]) {
    position: relative;
    touch-action: manipulation;
  }
  .message-agent .markdown-content a:is([href^="#phrase-links-"], [href^="/c/"][href*="#m-"])::after {
    content: "";
    position: absolute;
    inset: -5px -2px;
  }
  .toc-mentions .toc-entry {
    min-height: 44px;
  }
  .phrase-popover-close {
    min-width: 44px;
    min-height: 44px;
  }
}

.toc-entry-chapter {
  margin-top: 8px;
  border-top: 1px solid var(--border);
  font-weight: 700;
  height: auto;
  min-height: 36px;
  padding: 10px 0.875rem 7px;
}
.toc-entry-chapter .toc-entry-label {
  white-space: normal;
}
</style>
