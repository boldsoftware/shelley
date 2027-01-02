// Shared types/helpers/injection key for ConversationDrawer.vue and its row
// child ConversationDrawerRow.vue. Mirrors the snippet/tags helpers from the
// React components/ConversationDrawer.tsx.
import type { ComputedRef, InjectionKey, Ref } from "vue";
import type { MenuItem } from "primevue/menuitem";
import type { Conversation, ConversationWithState } from "../../types";
import type { TranslationKeys } from "../../i18n/types";
import type { OfferedTag } from "../../utils/tagFilter";
import type { Chapter } from "../../utils/chapterSearch";
import type { Activity, ActivityMark } from "../../utils/workingConversations";

export type GroupBy =
  | "none"
  | "priority"
  | "project"
  | "daily"
  | "cwd"
  | "git_repo"
  | "tag"
  | "participants";

// How much of a conversation a drawer row shows: "short" is its title alone,
// "medium" adds its preview line, "full" adds its tags, place, badges, git
// line and subagents.
export type RowSize = "short" | "medium" | "full";
export const ROW_SIZES: readonly RowSize[] = ["short", "medium", "full"];

// Parses the JSON-encoded tags field on a Conversation. Tolerates the empty
// string and malformed JSON (treated as no tags).
export function parseTags(conversation: Conversation): string[] {
  if (!conversation.tags) return [];
  try {
    const parsed = JSON.parse(conversation.tags);
    return Array.isArray(parsed) ? parsed.filter((t) => typeof t === "string") : [];
  } catch {
    return [];
  }
}

// SNIPPET_MARK_START / END match db.SnippetMarkStart / SnippetMarkEnd on the
// server. The server wraps every matched FTS term in these sentinel bytes.
export const SNIPPET_MARK_START = "\x02";
export const SNIPPET_MARK_END = "\x03";

export function stripSnippetMarks(snippet: string): string {
  return snippet.split(SNIPPET_MARK_START).join("").split(SNIPPET_MARK_END).join("");
}

export interface SnippetSegment {
  text: string;
  mark: boolean;
}

// Split a snippet into plain/marked runs so the row can render <mark> spans
// without v-html. Mirrors renderSnippet() in the React component.
export function renderSnippetSegments(snippet: string): SnippetSegment[] {
  const out: SnippetSegment[] = [];
  let i = 0;
  while (i < snippet.length) {
    const start = snippet.indexOf(SNIPPET_MARK_START, i);
    if (start === -1) {
      out.push({ text: snippet.slice(i), mark: false });
      break;
    }
    if (start > i) out.push({ text: snippet.slice(i, start), mark: false });
    const end = snippet.indexOf(SNIPPET_MARK_END, start + 1);
    if (end === -1) {
      out.push({ text: snippet.slice(start + 1), mark: false });
      break;
    }
    out.push({ text: snippet.slice(start + 1, end), mark: true });
    i = end + 1;
  }
  return out;
}

// The context shared from ConversationDrawer.vue down to its row children.
export interface DrawerCtx {
  selectionMode: Ref<boolean>;
  selectionIds: Ref<Set<string>>;
  selectableIds: ComputedRef<Set<string>>;
  bulkBusy: Ref<boolean>;
  toggleSelection: (event: MouseEvent | KeyboardEvent, conversation: Conversation) => void;
  t: (key: keyof TranslationKeys) => string;
  currentConversationId: ComputedRef<string | null>;
  searchText: ComputedRef<string>;
  searchQuery: Ref<string>;
  searchOpen: Ref<boolean>;
  chapterIndex: Ref<Record<string, Chapter[]>>;
  chapterScores: ComputedRef<Map<string, number>>;
  showParticipantBadges: ComputedRef<boolean>;
  // Number of live terminals pinned to each conversation. Rows show a badge
  // when a conversation has more than one.
  terminalCounts: ComputedRef<Record<string, number>>;
  subagentsByParent: ComputedRef<Record<string, ConversationWithState[]>>;
  // utils/workingConversations: where work runs, and what a row shows of it.
  workingIds: ComputedRef<Set<string>>;
  activity: (id: string) => Activity | null;
  activityMark: (id: string) => ActivityMark | null;
  waitDetails: (id: string) => ConversationWithState["wait_details"] | undefined;
  activityColumns: Ref<boolean>;
  showAttentionPopovers: Ref<boolean>;

  expandedSubagents: Ref<Set<string>>;
  seenIds: Ref<Set<string> | null>;
  copiedConvId: Ref<string | null>;
  pendingDeleteId: Ref<string | null>;
  pendingDeleteRef: Ref<HTMLElement | null>;
  editingId: Ref<string | null>;
  editingSlug: Ref<string>;
  renameInputRef: Ref<HTMLInputElement | null>;
  tagEditorId: Ref<string | null>;
  tagInput: Ref<string>;
  tagEditorRef: Ref<HTMLElement | null>;
  tagInputRef: Ref<HTMLInputElement | null>;
  draftLabels: ComputedRef<Record<string, string>>;
  groupBy: Ref<GroupBy>;
  rowSize: Ref<RowSize>;
  // Tag filter: the selection is derived from the search query (`tag:foo`),
  // so toggling a chip edits that query.
  selectedTags: Ref<string[]>;
  selectedUsers: Ref<string[]>;
  toggleTagFilter: (tag: string) => void;
  formatCwdForDisplay: (p: string | null | undefined) => string | null;
  // Where a conversation works: its directory, or VM:directory for one
  // that works on a VM over ssh (its directory here is a scratch directory).
  workingDirectory: (c: Conversation) => { text: string; title: string } | null;
  handleModifiedClick: (e: MouseEvent, conversation: Conversation) => boolean;
  handleAuxClick: (e: MouseEvent, conversation: Conversation) => void;
  selectConversation: (c: Conversation, question?: number) => void;
  toggleSubagents: (e: MouseEvent, conversationId: string) => void;
  handleStartRename: (e: MouseEvent, conversation: Conversation) => void;
  // A row's actions, shared by its "…" menu and the drawer's right-click menu.
  conversationActions: (conversation: Conversation) => MenuItem[];
  openContextMenu: (e: MouseEvent, conversation: Conversation) => void;
  // The row the right-click menu is open on, if any.
  contextMenuId: Ref<string | null>;
  handleRename: (conversationId: string) => void;
  handleRenameKeyDown: (e: KeyboardEvent, conversationId: string) => void;
  handleAddTag: (conversation: Conversation, tag?: string) => Promise<void>;
  // Tag-editor dropdown: existing tags matching `typed` anywhere, best-first.
  matchTagOffers: (conversation: Conversation, typed: string) => OfferedTag[];
  handleRemoveTag: (conversation: Conversation, tag: string) => void;
  handleUnarchive: (e: MouseEvent, conversationId: string) => void;
  handleCopyGitHash: (e: MouseEvent, hash: string, convId: string) => void;
  handleDeleteClick: (e: MouseEvent, conversationId: string) => void;
  handleConfirmDelete: (e: MouseEvent, conversationId: string) => void;
  handleCancelDelete: (e: MouseEvent) => void;
}

export const DrawerCtxKey: InjectionKey<DrawerCtx> = Symbol("shelley-conversation-drawer");
