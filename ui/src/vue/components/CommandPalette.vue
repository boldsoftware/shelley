<!-- Vue port of components/CommandPalette.tsx. Cmd/Ctrl+K fuzzy command +
     conversation-jump palette. PRESERVES the class/testid/aria/text contract:
     .command-palette-overlay, .command-palette, .command-palette-input,
     .command-palette-list, .command-palette-item(.selected), data-index, the
     kbd footer, and the within-palette keyboard nav. Uses api, messageStore,
     useMarkdownMode (instead of MarkdownContext), useI18n, tildify.

     Public API (consumed by ChatInterface):
       Props:
         isOpen: boolean
         conversations: ConversationWithState[]
         currentConversation: ConversationWithState | null
         hasCwd: boolean
       Emits (mirror the React callback props 1:1):
         (e: "close"): void                                  // onClose
         (e: "new-conversation"): void                       // onNewConversation
         (e: "new-conversation-with-cwd", cwd: string): void // onNewConversationWithCwd
         (e: "set-conversation-cwd", cwd: string): void      // onSetConversationCwd
         (e: "select-conversation", c: ConversationWithState): void // onSelectConversation
         (e: "archive-conversation", id: string): void       // onArchiveConversation
         (e: "open-diff-viewer"): void                        // onOpenDiffViewer
         (e: "open-git-graph"): void                          // onOpenGitGraph
         (e: "open-terminal"): void                           // onOpenTerminal
         (e: "open-file-finder"): void                       // onOpenFileFinder
         (e: "open-models-modal"): void                       // onOpenModelsModal
         (e: "open-mcp-servers-modal"): void                  // onOpenMcpServersModal
         (e: "open-integrations-modal"): void                 // onOpenIntegrationsModal
         (e: "open-notifications-modal"): void                // onOpenNotificationsModal
         (e: "open-feature-flags-modal"): void                // onOpenFeatureFlagsModal
         (e: "open-secrets-modal"): void                      // onOpenSecretsModal
         (e: "open-favicon-emoji-picker"): void                // onOpenFaviconEmojiPicker
         (e: "open-embed-modal"): void                        // onOpenEmbedModal
         (e: "next-conversation"): void                       // onNextConversation
         (e: "previous-conversation"): void                   // onPreviousConversation
         (e: "next-user-message"): void                       // onNextUserMessage
         (e: "previous-user-message"): void                   // onPreviousUserMessage -->
<template>
  <Modal
    v-if="isOpen"
    :is-open="isOpen"
    :title="t('searchPlaceholder')"
    mask-class="command-palette-overlay"
    @close="emit('close')"
  >
    <template #panel>
    <div class="command-palette">
      <div class="command-palette-input-wrapper">
        <svg
          class="command-palette-search-icon"
          fill="none"
          stroke="currentColor"
          viewBox="0 0 24 24"
          width="20"
          height="20"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            :stroke-width="2"
            d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z"
          />
        </svg>
        <input
          ref="inputRef"
          type="text"
          class="command-palette-input"
          :placeholder="t('searchPlaceholder')"
          :value="query"
          @input="query = ($event.target as HTMLInputElement).value"
          @keydown="handleKeyDown"
        />
        <div v-if="isSearching" class="command-palette-spinner" />
        <div class="command-palette-shortcut">
          <kbd>esc</kbd>
        </div>
      </div>

      <div ref="listRef" class="command-palette-list">
        <div v-if="displayItems.length === 0" class="command-palette-empty">
          {{ isSearching ? t("searching") : t("noResults") }}
        </div>
        <template v-else>
          <div
            v-for="(item, index) in displayItems"
            :key="item.id"
            :data-index="index"
            :class="`command-palette-item ${index === selectedIndex ? 'selected' : ''}`"
            @click="onItemClick($event, item)"
            @auxclick="onItemAuxClick($event, item)"
            @mousemove="selectedIndex = index"
          >
            <div class="command-palette-item-icon" v-html="item.icon"></div>
            <div class="command-palette-item-content">
              <div class="command-palette-item-title">
                <template
                  v-for="(seg, i) in highlightSearchMatches(
                    item.title,
                    item.type === 'conversation' && item.url ? query.trim() : '',
                  )"
                  :key="i"
                >
                  <mark v-if="seg.mark" class="conversation-snippet-mark">{{ seg.text }}</mark>
                  <template v-else>{{ seg.text }}</template>
                </template>
              </div>
              <div v-if="item.subtitle" class="command-palette-item-subtitle">
                {{ item.subtitle }}
              </div>
            </div>
            <div v-if="item.shortcut" class="command-palette-item-shortcut">
              <kbd>{{ item.shortcut }}</kbd>
            </div>
            <div v-else-if="item.type === 'action'" class="command-palette-item-badge">
              {{ t("action") }}
            </div>
          </div>
        </template>
      </div>

      <div class="command-palette-footer">
        <span>
          <kbd>↑</kbd>
          <kbd>↓</kbd> {{ t("toNavigate") }}
        </span>
        <span> <kbd>↵</kbd> {{ t("toSelect") }} </span>
        <span> <kbd>esc</kbd> {{ t("toClose") }} </span>
      </div>
    </div>
    </template>
  </Modal>
</template>

<script setup lang="ts">
import { computed, ref, watch } from "vue";
import Modal from "./Modal.vue";
import type { ConversationWithState } from "../../types";
import type { Locale, TranslationKeys } from "../../i18n/types";
import { api } from "../../services/api";
import { messageStore } from "../../services/messageStore";
import { useMarkdownMode } from "../composables/markdownMode";
import { useConversationView, type ConversationViewMode } from "../composables/conversationView";
import { usesMessageUserTool } from "../../utils/conversationView";
import { useI18n } from "../composables/i18n";
import { tildifyPath } from "../../utils/tildify";
import { isImeComposing } from "../../utils/imeComposing";
import { highlightSearchMatches } from "../../utils/searchHighlight";
import { menuShortcutLabel } from "../../utils/menuShortcuts";
import { storedSelectedCwd } from "../../utils/selectedCwd";
import { workspaceMode } from "../../utils/workspaceMode";
import type { RecordingMode } from "./recordingDestination";

interface CommandItem {
  id: string;
  type: "action" | "conversation";
  title: string;
  subtitle?: string;
  shortcut?: string;
  /** Raw SVG markup (sanitized, app-authored) rendered via v-html. */
  icon?: string;
  action: () => void;
  /** If set, cmd/ctrl/shift/middle-click opens this URL in a new tab. */
  url?: string;
  keywords?: string[];
  priority?: number;
}

const props = defineProps<{
  isOpen: boolean;
  conversations: ConversationWithState[];
  currentConversation: ConversationWithState | null;
  isAssistant?: boolean;
  hasCwd: boolean;
  canRecordAudio: boolean;
  canRecordScreen: boolean;
}>();

const emit = defineEmits<{
  (e: "record", mode: RecordingMode): void;
  (e: "close"): void;
  (e: "new-conversation"): void;
  (e: "new-conversation-with-cwd", cwd: string): void;
  (e: "set-conversation-cwd", cwd: string): void;
  (e: "select-conversation", c: ConversationWithState): void;
  (e: "archive-conversation", id: string): void;
  (e: "open-diff-viewer"): void;
  (e: "open-git-graph"): void;
  (e: "open-terminal"): void;
  (e: "open-file-finder"): void;
  (e: "open-models-modal"): void;
  (e: "edit-profiles"): void;
  (e: "open-mcp-servers-modal"): void;
  (e: "open-executable-tools-modal"): void;
  (e: "open-integrations-modal"): void;
  (e: "open-notifications-modal"): void;
  (e: "open-live-settings"): void;
  (e: "open-feature-flags-modal"): void;
  (e: "open-secrets-modal"): void;
  (e: "open-favicon-emoji-picker"): void;
  (e: "open-embed-modal"): void;
  (e: "next-conversation"): void;
  (e: "previous-conversation"): void;
  (e: "next-user-message"): void;
  (e: "previous-user-message"): void;
}>();

const { markdownMode, setMarkdownMode } = useMarkdownMode();
// Brevity (the conversation view toggle). Shares its state with the overflow
// menu's Brevity control, ChatInterface's renderer, and the shortcut.
const messageUserEnabled = computed(() =>
  usesMessageUserTool(props.currentConversation?.conversation_options),
);
const { nextViewMode, toggleConversationViewMode } = useConversationView(messageUserEnabled);
const BREVITY_VIEW_LABELS: Record<ConversationViewMode, keyof TranslationKeys> = {
  all: "seeAllMessages",
  brief: "seeChatOnly",
  "end-of-turn": "seeEndOfTurnMessagesOnly",
};
const { t, locale, setLocale } = useI18n();

const query = ref("");
const selectedIndex = ref(0);
const searchResults = ref<ConversationWithState[]>([]);
const isSearching = ref(false);
const isCreatingWorktree = ref(false);
const newConvGitRepoRoot = ref<string | null>(null);
const newConvGitWorktreeRoot = ref<string | null>(null);
const inputRef = ref<HTMLInputElement | null>(null);
const listRef = ref<HTMLDivElement | null>(null);

// --- Icon markup (identical to the React JSX icons) ---
const SVG_OPEN =
  '<svg fill="none" stroke="currentColor" viewBox="0 0 24 24" width="16" height="16">';
const ICON_MICROPHONE = `${SVG_OPEN}<rect x="9" y="2" width="6" height="12" rx="3" /><path stroke-linecap="round" stroke-linejoin="round" d="M5 10v2a7 7 0 0014 0v-2M12 19v3m-4 0h8" /></svg>`;
const ICON_SCREEN = `${SVG_OPEN}<rect x="3" y="5" width="13" height="14" rx="2" /><path stroke-linecap="round" stroke-linejoin="round" d="m16 10 5-3v10l-5-3z" /></svg>`;
const ICON_PLUS = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 4v16m8-8H4" /></svg>`;
const ICON_DOWN = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 14l-7 7m0 0l-7-7m7 7V3" /></svg>`;
const ICON_UP = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 10l7-7m0 0l7 7m-7-7v18" /></svg>`;
const ICON_DIFF = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg>`;
const ICON_GRAPH = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M6 3v12m0 0a3 3 0 103 3 3 3 0 00-3-3zm0-12a3 3 0 100 6 3 3 0 000-6zm12 0a3 3 0 100 6 3 3 0 000-6zm0 6c0 4-6 4-6 9" /></svg>`;
const ICON_TERMINAL = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 9l3 3-3 3m5 0h3M5 20h14a2 2 0 002-2V6a2 2 0 00-2-2H5a2 2 0 00-2 2v12a2 2 0 002 2z" /></svg>`;
const ICON_COG = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z" /><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 12a3 3 0 11-6 0 3 3 0 016 0z" /></svg>`;
const ICON_SERVER = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 12h14M5 12a2 2 0 01-2-2V6a2 2 0 012-2h14a2 2 0 012 2v4a2 2 0 01-2 2M5 12a2 2 0 00-2 2v4a2 2 0 002 2h14a2 2 0 002-2v-4a2 2 0 00-2-2m-2-4h.01M17 16h.01" /></svg>`;
const ICON_BELL = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 17h5l-1.405-1.405A2.032 2.032 0 0118 14.158V11a6.002 6.002 0 00-4-5.659V5a2 2 0 10-4 0v.341C7.67 6.165 6 8.388 6 11v3.159c0 .538-.214 1.055-.595 1.436L4 17h5m6 0v1a3 3 0 11-6 0v-1m6 0H9" /></svg>`;
const ICON_SMILE = `${SVG_OPEN}<circle cx="12" cy="12" r="9" stroke-width="2" /><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8.5 14a4 4 0 007 0M9 9.5h.01M15 9.5h.01" /></svg>`;
const ICON_CODE = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M10 20l4-16m4 4l4 4-4 4M6 16l-4-4 4-4" /></svg>`;
const ICON_FLAG = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 21V5a2 2 0 012-2h11l-2 4 2 4H5v10" /></svg>`;
const ICON_LOCK = `${SVG_OPEN}<rect x="5" y="11" width="14" height="10" rx="2" stroke-width="2" /><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 11V7a4 4 0 018 0v4" /></svg>`;
const ICON_MARKDOWN = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M4 6h16M4 12h8m-8 6h16" /></svg>`;
// The overflow menu's Brevity icon (a list), redrawn for the palette's 16px box:
// the menu version's hairline strokes and 1.4r dots vanish at this size.
const ICON_BREVITY = `${SVG_OPEN}<path stroke-linecap="round" stroke-width="2" d="M9 6h11M9 12h11M9 18h11" /><circle cx="4.5" cy="6" r="1.9" fill="currentColor" stroke="none" /><circle cx="4.5" cy="12" r="1.9" fill="currentColor" stroke="none" /><circle cx="4.5" cy="18" r="1.9" fill="currentColor" stroke="none" /></svg>`;
const ICON_ARCHIVE = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 8h14M5 8a2 2 0 110-4h14a2 2 0 110 4M5 8v10a2 2 0 002 2h10a2 2 0 002-2V8m-9 4h4" /></svg>`;
const ICON_FOLDER = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 7v10a2 2 0 002 2h14a2 2 0 002-2V9a2 2 0 00-2-2h-6l-2-2H5a2 2 0 00-2 2z" /></svg>`;
const ICON_HOME = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 12l2-2m0 0l7-7 7 7m-14 0v10a1 1 0 001 1h3m10-11l2 2m-2-2v10a1 1 0 01-1 1h-3m-6 0a1 1 0 001-1v-4a1 1 0 011-1h2a1 1 0 011 1v4a1 1 0 001 1m-6 0h6" /></svg>`;
const ICON_WORKTREE = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 7v8a2 2 0 002 2h6M8 7V5a2 2 0 012-2h4.586a1 1 0 01.707.293l4.414 4.414a1 1 0 01.293.707V15a2 2 0 01-2 2h-2M8 7H6a2 2 0 00-2 2v10a2 2 0 002 2h8a2 2 0 002-2v-2" /></svg>`;
const ICON_LANG = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 5h12M9 3v2m1.048 9.5A18.022 18.022 0 016.412 9m6.088 9h7M11 21l5-10 5 10M12.751 5C11.783 10.77 8.07 15.61 3 18.129" /></svg>`;
const ICON_TRASH = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6M1 7h22M9 7V4a2 2 0 012-2h2a2 2 0 012 2v3" /></svg>`;
const ICON_CHAT = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 12h.01M12 12h.01M16 12h.01M21 12c0 4.418-4.03 8-9 8a9.863 9.863 0 01-4.255-.949L3 20l1.395-3.72C3.512 15.042 3 13.574 3 12c0-4.418 4.03-8 9-8s9 3.582 9 8z" /></svg>`;
const ICON_FILE = `${SVG_OPEN}<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg>`;

// Simple fuzzy match for actions - returns score (higher is better), -1 if no match
function fuzzyMatch(q: string, text: string): number {
  const lowerQuery = q.toLowerCase();
  const lowerText = text.toLowerCase();
  if (lowerText === lowerQuery) return 1000;
  if (lowerText.startsWith(lowerQuery)) return 500 + (lowerQuery.length / lowerText.length) * 100;
  if (lowerText.includes(lowerQuery)) return 100 + (lowerQuery.length / lowerText.length) * 50;
  let queryIdx = 0;
  let score = 0;
  let consecutiveBonus = 0;
  for (let i = 0; i < lowerText.length && queryIdx < lowerQuery.length; i++) {
    if (lowerText[i] === lowerQuery[queryIdx]) {
      score += 1 + consecutiveBonus;
      consecutiveBonus += 0.5;
      queryIdx++;
    } else {
      consecutiveBonus = 0;
    }
  }
  if (queryIdx !== lowerQuery.length) return -1;
  return score;
}

watch(query, (q, _old, onCleanup) => {
  const searchQuery = q.trim();
  searchResults.value = [];
  isSearching.value = false;
  if (!searchQuery) return;

  const controller = new AbortController();
  isSearching.value = true;
  const timeout = window.setTimeout(async () => {
    try {
      const results = await api.searchConversationsFTS(searchQuery, controller.signal);
      if (!controller.signal.aborted) searchResults.value = results;
    } catch (err) {
      if (!controller.signal.aborted) console.error("Failed to search conversations:", err);
    } finally {
      if (!controller.signal.aborted) isSearching.value = false;
    }
  }, 150);
  onCleanup(() => {
    clearTimeout(timeout);
    controller.abort();
  });
});

// When the palette opens, look up git roots for the locally-selected cwd.
watch(
  [() => props.isOpen, () => props.currentConversation],
  () => {
    if (!props.isOpen) {
      newConvGitRepoRoot.value = null;
      newConvGitWorktreeRoot.value = null;
      return;
    }
    const cwd =
      props.currentConversation?.cwd ||
      storedSelectedCwd() ||
      window.__SHELLEY_INIT__?.default_cwd ||
      null;
    if (!cwd) return;
    let cancelled = false;
    api
      .listDirectory(cwd)
      .then((res) => {
        if (cancelled) return;
        newConvGitRepoRoot.value = res.git_repo_root ?? null;
        newConvGitWorktreeRoot.value = res.git_worktree_root ?? null;
      })
      .catch((err) => console.error("Failed to list dir for git roots:", err));
    // (cancellation handled implicitly: a newer open resets refs first)
    void cancelled;
  },
  { immediate: true },
);

// Build action items (always available).
const actionItems = computed<CommandItem[]>(() => {
  const items: CommandItem[] = [];

  items.push({
    id: "new-conversation",
    type: "action",
    title: t("newConversationAction"),
    subtitle: t("startNewConversation"),
    icon: ICON_PLUS,
    action: () => {
      emit("new-conversation");
      emit("close");
    },
    keywords: ["new", "create", "start", "conversation", "chat"],
  });

  for (const mode of ["microphone", "screen"] as const) {
    if (!(mode === "screen" ? props.canRecordScreen : props.canRecordAudio)) continue;
    items.push({
      id: `record-${mode}`,
      type: "action",
      title: mode === "screen" ? "Record audio and screen" : "Record audio",
      shortcut: menuShortcutLabel(mode === "screen" ? "recordScreen" : "recordAudio"),
      icon: mode === "screen" ? ICON_SCREEN : ICON_MICROPHONE,
      action: () => {
        emit("record", mode);
        emit("close");
      },
      keywords: mode === "screen"
        ? ["record", "audio", "voice", "microphone", "screen", "window", "video", "capture"]
        : ["record", "audio", "voice", "microphone", "dictation", "transcribe"],
    });
  }

  const homeDir = window.__SHELLEY_INIT__?.home_dir;
  if (homeDir) {
    items.push({
      id: "new-conversation-home",
      type: "action",
      title: t("newConversationInHomeDirectory"),
      subtitle: homeDir,
      icon: ICON_HOME,
      action: () => {
        emit("new-conversation-with-cwd", homeDir);
        emit("close");
      },
      keywords: ["new", "create", "start", "conversation", "chat", "home", "$HOME", "~"],
    });
  }

  items.push({
    id: "next-conversation",
    type: "action",
    title: t("nextConversation"),
    subtitle: t("switchToNext"),
    shortcut: "Alt+↓",
    icon: ICON_DOWN,
    action: () => {
      emit("next-conversation");
      emit("close");
    },
    keywords: ["next", "down", "forward", "conversation", "switch"],
  });

  items.push({
    id: "previous-conversation",
    type: "action",
    title: t("previousConversation"),
    subtitle: t("switchToPrevious"),
    shortcut: "Alt+↑",
    icon: ICON_UP,
    action: () => {
      emit("previous-conversation");
      emit("close");
    },
    keywords: ["previous", "up", "back", "conversation", "switch"],
  });

  items.push({
    id: "next-user-message",
    type: "action",
    title: t("nextUserMessage"),
    subtitle: t("jumpToNextMessage"),
    shortcut: "Ctrl+M, N",
    icon: ICON_DOWN,
    action: () => {
      emit("next-user-message");
      emit("close");
    },
    keywords: ["next", "down", "forward", "user", "message", "navigate", "jump"],
  });

  items.push({
    id: "previous-user-message",
    type: "action",
    title: t("previousUserMessage"),
    subtitle: t("jumpToPreviousMessage"),
    shortcut: "Ctrl+M, P",
    icon: ICON_UP,
    action: () => {
      emit("previous-user-message");
      emit("close");
    },
    keywords: ["previous", "up", "back", "user", "message", "navigate", "jump"],
  });

  if (props.hasCwd) {
    items.push({
      id: "open-diffs",
      type: "action",
      title: t("viewDiffs"),
      subtitle: t("openGitDiffViewer"),
      shortcut: menuShortcutLabel("diffs"),
      icon: ICON_DIFF,
      action: () => {
        emit("open-diff-viewer");
        emit("close");
      },
      keywords: ["diff", "git", "changes", "view", "compare"],
    });

    items.push({
      id: "open-git-graph",
      type: "action",
      title: t("gitGraph"),
      subtitle: t("openGitGraphViewer"),
      shortcut: menuShortcutLabel("gitGraph"),
      icon: ICON_GRAPH,
      action: () => {
        emit("open-git-graph");
        emit("close");
      },
      keywords: ["git", "graph", "log", "commits", "history", "branch", "tree"],
    });
  }

  items.push({
    id: "open-terminal",
    type: "action",
    title: "Open Terminal",
    subtitle: "Start a new interactive shell",
    icon: ICON_TERMINAL,
    action: () => {
      emit("open-terminal");
      emit("close");
    },
    keywords: ["terminal", "shell", "bash", "zsh", "fish", "login", "console", "tty", "pty"],
  });

  items.push({
    id: "open-file-finder",
    type: "action",
    title: "Edit a file",
    subtitle: "Fuzzy-find a file under the working directory",
    shortcut: menuShortcutLabel("editFile"),
    icon: ICON_FILE,
    action: () => {
      emit("open-file-finder");
      emit("close");
    },
    keywords: ["file", "edit", "open", "find", "fuzzy", "finder", "editor", "path", "goto"],
  });

  items.push({
    id: "edit-profiles",
    type: "action",
    title: t("editProfilesAction"),
    icon: ICON_COG,
    action: () => {
      emit("edit-profiles");
      emit("close");
    },
    keywords: ["edit", "manage", "profiles"],
  });

  items.push({
    id: "manage-models",
    type: "action",
    title: t("addRemoveModelsKeys"),
    subtitle: t("configureModels"),
    icon: ICON_COG,
    action: () => {
      emit("open-models-modal");
      emit("close");
    },
    keywords: [
      "model",
      "key",
      "api",
      "configure",
      "settings",
      "anthropic",
      "openai",
      "gemini",
      "custom",
    ],
  });

  items.push({
    id: "mcp-servers",
    type: "action",
    title: t("mcpServers"),
    subtitle: t("configureMcpServers"),
    icon: ICON_SERVER,
    action: () => {
      emit("open-mcp-servers-modal");
      emit("close");
    },
    keywords: ["mcp", "server", "tools", "oauth", "login"],
  });
  items.push({
    id: "executable-tools",
    type: "action",
    title: "Executable tools",
    subtitle: "Manage local programs available to profiles",
    icon: `${SVG_OPEN}<path d="m7 4 13 8-13 8z" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round"/></svg>`,
    action: () => {
      emit("open-executable-tools-modal");
      emit("close");
    },
    keywords: ["executable", "tools", "binary", "describe"],
  });

  if (window.__SHELLEY_INIT__?.is_exe_dev) {
    items.push({
      id: "vm-integrations",
      type: "action",
      title: t("vmIntegrations"),
      subtitle: t("viewIntegrationsAvailable"),
      icon: ICON_COG,
      action: () => {
        emit("open-integrations-modal");
        emit("close");
      },
      keywords: ["integration", "attach", "credential", "permission", "exe.dev", "vm"],
    });
  }

  items.push({
    id: "live-settings",
    type: "action",
    title: "Live settings",
    subtitle: "Voice, speaking pace and background updates",
    icon: ICON_MICROPHONE,
    action: () => {
      emit("open-live-settings");
      emit("close");
    },
    keywords: ["live", "voice", "call", "speech", "pace", "speed", "heartbeat", "updates", "settings"],
  });

  items.push({
    id: "notification-settings",
    type: "action",
    title: t("notificationSettings"),
    subtitle: t("configureNotifications"),
    icon: ICON_BELL,
    action: () => {
      emit("open-notifications-modal");
      emit("close");
    },
    keywords: ["notification", "notify", "alert", "discord", "webhook", "browser", "favicon"],
  });

  // Workspace mode's favicon is exe's logo, not the emoji.
  if (!workspaceMode) {
    items.push({
      id: "favicon-emoji",
      type: "action",
      title: t("faviconEmoji"),
      subtitle: t("pickFaviconEmoji"),
      icon: ICON_SMILE,
      action: () => {
        emit("open-favicon-emoji-picker");
        emit("close");
      },
      keywords: ["favicon", "emoji", "icon", "tab", "change", "edit", "customize"],
    });
  }

  items.push({
    id: "edit-with-shelley",
    type: "action",
    title: t("editWithShelley"),
    subtitle: t("editWithShelleyAction"),
    icon: ICON_CODE,
    action: () => {
      emit("open-embed-modal");
      emit("close");
    },
    keywords: [
      "embed",
      "iframe",
      "frame",
      "script",
      "snippet",
      "website",
      "page",
      "site",
      "origin",
    ],
  });

  items.push({
    id: "secrets",
    type: "action",
    title: "Secrets",
    subtitle: "View captured secrets",
    icon: ICON_LOCK,
    action: () => {
      emit("open-secrets-modal");
      emit("close");
    },
    keywords: ["secret", "password", "key", "token", "credential"],
  });

  items.push({
    id: "feature-flags",
    type: "action",
    title: "Feature flags",
    subtitle: "Toggle experimental features",
    icon: ICON_FLAG,
    action: () => {
      emit("open-feature-flags-modal");
      emit("close");
    },
    keywords: ["feature", "flag", "flags", "experiment", "toggle", "override"],
  });

  // Brevity: the menu's conversation-view toggle. The title names the action;
  // the subtitle names the view it switches to, in the menu's own words.
  items.push({
    id: "toggle-brevity",
    type: "action",
    title: "Toggle Brevity",
    subtitle: t(BREVITY_VIEW_LABELS[nextViewMode.value]),
    shortcut: menuShortcutLabel("brevity"),
    icon: ICON_BREVITY,
    action: () => {
      toggleConversationViewMode();
      emit("close");
    },
    keywords: [
      "brevity",
      "brief",
      "view",
      "chat only",
      "end of turn",
      "all messages",
      "toggle",
      "filter",
      "hide tool calls",
    ],
  });

  const mdLabels: Record<
    string,
    { title: string; subtitle: string; next: "off" | "agent" | "all" }
  > = {
    off: { title: t("enableMarkdownAgent"), subtitle: t("renderMarkdownAgent"), next: "agent" },
    agent: { title: t("enableMarkdownAll"), subtitle: t("renderMarkdownAll"), next: "all" },
    all: { title: t("disableMarkdown"), subtitle: t("showPlainText"), next: "off" },
  };
  const md = mdLabels[markdownMode.value];
  items.push({
    id: "toggle-markdown",
    type: "action",
    title: md.title,
    subtitle: md.subtitle,
    icon: ICON_MARKDOWN,
    action: () => {
      setMarkdownMode(md.next);
      emit("close");
    },
    keywords: ["markdown", "render", "format", "rich", "text", "plain"],
  });

  // Archive current conversation
  if (
    props.currentConversation &&
    !(workspaceMode && props.isAssistant) &&
    !props.currentConversation.archived
  ) {
    const conv = props.currentConversation;
    items.push({
      id: "archive-conversation",
      type: "action",
      title: t("archiveConversationAction"),
      subtitle: t("archiveCurrentConversation"),
      shortcut: menuShortcutLabel("archive"),
      icon: ICON_ARCHIVE,
      action: () => {
        emit("archive-conversation", conv.conversation_id);
        emit("close");
      },
      keywords: ["archive", "hide", "remove", "close"],
    });
  }

  // "Set new conversation dir to git root / workspace root" actions.
  const cwdRepoRoot = props.currentConversation?.git_repo_root || newConvGitRepoRoot.value;
  const cwdWorktreeRoot =
    props.currentConversation?.git_worktree_root || newConvGitWorktreeRoot.value;
  const cwdNow =
    props.currentConversation?.cwd ||
    storedSelectedCwd() ||
    window.__SHELLEY_INIT__?.default_cwd ||
    null;

  if (cwdRepoRoot && cwdRepoRoot !== cwdNow) {
    items.push({
      id: "set-dir-git-root",
      type: "action",
      title: `${t("setWorkingDirToRepoRoot")} (${tildifyPath(cwdRepoRoot)})`,
      subtitle: cwdRepoRoot,
      icon: ICON_FOLDER,
      priority: 1000,
      action: () => {
        emit("set-conversation-cwd", cwdRepoRoot);
        emit("close");
      },
      keywords: [
        "cd",
        "change",
        "set",
        "dir",
        "directory",
        "cwd",
        "git",
        "root",
        "toplevel",
        "repo",
      ],
    });
  }
  if (cwdWorktreeRoot && cwdWorktreeRoot !== cwdNow && cwdWorktreeRoot !== cwdRepoRoot) {
    items.push({
      id: "set-dir-git-workspace-root",
      type: "action",
      title: `${t("setWorkingDirToMainRepo")} (${tildifyPath(cwdWorktreeRoot)})`,
      subtitle: cwdWorktreeRoot,
      icon: ICON_FOLDER,
      priority: 1000,
      action: () => {
        emit("set-conversation-cwd", cwdWorktreeRoot);
        emit("close");
      },
      keywords: [
        "cd",
        "change",
        "set",
        "dir",
        "directory",
        "cwd",
        "git",
        "workspace",
        "worktree",
        "main",
        "repo",
        "root",
      ],
    });
  }

  // New conversation in repo root (only when current cwd is a worktree)
  if (props.currentConversation?.git_worktree_root) {
    const worktreeRoot = props.currentConversation.git_worktree_root;
    items.push({
      id: "new-in-repo-root",
      type: "action",
      title: t("newConversationInMainRepo"),
      subtitle: worktreeRoot,
      icon: ICON_FOLDER,
      action: () => {
        emit("new-conversation-with-cwd", worktreeRoot);
        emit("close");
      },
      keywords: ["new", "repo", "root", "main", "repository", "worktree"],
    });
  }

  // New conversation in new worktree
  if (props.currentConversation?.git_repo_root && props.currentConversation?.cwd) {
    const convCwd = props.currentConversation.cwd;
    items.push({
      id: "new-in-worktree",
      type: "action",
      title: t("newConversationInNewWorktree"),
      subtitle: t("createNewWorktree"),
      icon: ICON_WORKTREE,
      action: async () => {
        if (isCreatingWorktree.value) return;
        isCreatingWorktree.value = true;
        try {
          const result = await api.createGitWorktree(convCwd);
          if (result.path) {
            emit("new-conversation-with-cwd", result.path);
            emit("close");
          }
        } catch (err) {
          console.error("Failed to create worktree:", err);
        } finally {
          isCreatingWorktree.value = false;
        }
      },
      keywords: ["new", "worktree", "branch", "git", "create"],
    });
  }

  // Clear the local cache (rotate the encryption key).
  items.push({
    id: "clear-local-cache",
    type: "action",
    title: "Clear local cache",
    subtitle: "Wipe cached conversations from this browser and rotate the encryption key",
    icon: ICON_TRASH,
    action: () => {
      void messageStore.wipeAndRotateKey().then(
        () => {
          window.location.reload();
        },
        (err) => {
          console.warn("clear-local-cache: rotation failed", err);
          window.alert("Failed to clear local cache. Please check your connection and try again.");
        },
      );
      emit("close");
    },
    keywords: [
      "clear",
      "cache",
      "wipe",
      "logout",
      "forget",
      "reset",
      "local",
      "privacy",
      "encrypt",
    ],
  });

  // Language switcher — one action per language.
  const languageOptions: {
    loc: Locale;
    flag: string;
    name: keyof TranslationKeys;
    nativeName: string;
    keywords: string[];
  }[] = [
    { loc: "en", flag: "🇺🇸", name: "english", nativeName: "English", keywords: ["english", "en"] },
    {
      loc: "ja",
      flag: "🇯🇵",
      name: "japanese",
      nativeName: "日本語",
      keywords: ["japanese", "ja", "日本語", "nihongo"],
    },
    {
      loc: "fr",
      flag: "🇫🇷",
      name: "french",
      nativeName: "Français",
      keywords: ["french", "fr", "français"],
    },
    {
      loc: "ru",
      flag: "🇷🇺",
      name: "russian",
      nativeName: "Русский",
      keywords: ["russian", "ru", "русский"],
    },
    {
      loc: "es",
      flag: "🇪🇸",
      name: "spanish",
      nativeName: "Español",
      keywords: ["spanish", "es", "español"],
    },
    {
      loc: "zh-CN",
      flag: "🇨🇳",
      name: "simplifiedChinese",
      nativeName: "简体中文",
      keywords: ["chinese", "simplified", "zh", "zh-cn", "中文", "简体"],
    },
    {
      loc: "zh-TW",
      flag: "🇹🇼",
      name: "traditionalChinese",
      nativeName: "繁體中文",
      keywords: ["chinese", "traditional", "zh", "zh-tw", "中文", "繁體"],
    },
    {
      loc: "vi",
      flag: "🇻🇳",
      name: "vietnamese",
      nativeName: "Tiếng Việt",
      keywords: ["vietnamese", "vi", "tiếng việt", "tieng viet"],
    },
    {
      loc: "upgoer5",
      flag: "🚀",
      name: "upgoerFive",
      nativeName: "Up-Goer Five",
      keywords: ["upgoer", "upgoer5", "simple", "xkcd", "ten hundred"],
    },
  ];
  for (const opt of languageOptions) {
    if (opt.loc === locale.value) continue;
    items.push({
      id: `switch-language-${opt.loc}`,
      type: "action",
      title: `${opt.flag} ${opt.nativeName}`,
      subtitle: `${t("switchLanguage")} — ${t(opt.name)}`,
      icon: ICON_LANG,
      action: () => {
        setLocale(opt.loc);
        emit("close");
      },
      keywords: ["language", "locale", "translate", "i18n", ...opt.keywords],
    });
  }

  return items;
});

function conversationToItem(conv: ConversationWithState): CommandItem {
  return {
    id: `conv-${conv.conversation_id}`,
    type: "conversation",
    title: conv.slug || conv.conversation_id,
    subtitle: conv.cwd || undefined,
    icon: ICON_CHAT,
    action: () => {
      emit("select-conversation", conv);
      emit("close");
    },
    url: conv.slug ? `/c/${conv.slug}` : undefined,
  };
}

const displayItems = computed<CommandItem[]>(() => {
  const trimmedQuery = query.value.trim();
  let filteredActions = actionItems.value;
  if (trimmedQuery) {
    filteredActions = actionItems.value
      .map((item) => {
        let maxScore = fuzzyMatch(trimmedQuery, item.title);
        if (item.subtitle) {
          const subtitleScore = fuzzyMatch(trimmedQuery, item.subtitle);
          if (subtitleScore > maxScore) maxScore = subtitleScore * 0.8;
        }
        if (item.keywords) {
          for (const keyword of item.keywords) {
            const keywordScore = fuzzyMatch(trimmedQuery, keyword);
            if (keywordScore > maxScore) maxScore = keywordScore * 0.7;
          }
        }
        return { item, score: maxScore > 0 ? maxScore + (item.priority ?? 0) : -1 };
      })
      .filter((entry) => entry.score > 0)
      .sort((a, b) => b.score - a.score)
      .map((entry) => entry.item);
  }
  const conversationsToShow = trimmedQuery ? searchResults.value : props.conversations;
  const conversationItems = conversationsToShow.map(conversationToItem);
  return [...filteredActions, ...conversationItems];
});

// Keep an exact action selected as conversation results arrive.
watch(displayItems, (items) => {
  const title = query.value.trim().toLowerCase();
  const exact = items.findIndex((item) => item.type === "action" && item.title.toLowerCase() === title);
  selectedIndex.value = Math.max(0, exact);
});

// Focus as soon as the dialog mounts so fast typing reaches the search box.
watch(inputRef, (input) => input?.focus(), { flush: "post" });

watch(
  () => props.isOpen,
  (open) => {
    if (open) {
      query.value = "";
      selectedIndex.value = 0;
      searchResults.value = [];

    }
  },
);

// Scroll selected item into view.
watch(selectedIndex, (idx) => {
  if (!listRef.value) return;
  const selectedElement = listRef.value.querySelector(`[data-index="${idx}"]`);
  selectedElement?.scrollIntoView({ block: "nearest" });
});

function handleKeyDown(e: KeyboardEvent) {
  if (isImeComposing(e)) return;
  switch (e.key) {
    case "ArrowDown":
      e.preventDefault();
      selectedIndex.value = Math.min(selectedIndex.value + 1, displayItems.value.length - 1);
      break;
    case "ArrowUp":
      e.preventDefault();
      selectedIndex.value = Math.max(selectedIndex.value - 1, 0);
      break;
    case "Enter":
      e.preventDefault();
      if (displayItems.value[selectedIndex.value]) {
        displayItems.value[selectedIndex.value].action();
      }
      break;

  }
}

function onItemClick(e: MouseEvent, item: CommandItem) {
  if (item.url && (e.metaKey || e.ctrlKey || e.shiftKey)) {
    e.preventDefault();
    e.stopPropagation();
    window.open(item.url, "_blank", "noopener");
    return;
  }
  item.action();
}
function onItemAuxClick(e: MouseEvent, item: CommandItem) {
  if (item.url && e.button === 1) {
    e.preventDefault();
    e.stopPropagation();
    window.open(item.url, "_blank", "noopener");
  }
}
</script>
