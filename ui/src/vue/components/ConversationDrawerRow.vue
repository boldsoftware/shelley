<!-- Row child of ConversationDrawer.vue. Renders one conversation-item (plus
     its expanded subagents). Split out of the parent only to avoid duplicating
     ~200 lines of markup; it has multiple root nodes so it renders inline with
     no wrapper element, preserving the .conversation-group > .conversation-item
     DOM contract the grouping e2e test relies on. All state/handlers come from
     the DrawerCtx inject. Mirrors renderConversationItem in the React source. -->
<template>
  <div
    :class="`conversation-item ${isActive ? 'active' : ''}${isNew ? ' conversation-item-enter' : ''}${unread ? ' conversation-item-unread' : ''}${ctx.contextMenuId.value === conversation.conversation_id ? ' context-menu-target' : ''}`"
    :data-conversation-id="conversation.conversation_id"
    :role="ctx.selectionMode.value ? 'checkbox' : 'link'"
    tabindex="0"
    :aria-current="isActive ? 'page' : undefined"
    :aria-checked="
      ctx.selectionMode.value ? ctx.selectionIds.value.has(conversation.conversation_id) : undefined
    "
    @keydown.enter.self.prevent="onRowClick"
    @keydown.space.self="onSelectionSpace"
    style="cursor: pointer"
    @click="onRowClick"
    @auxclick="ctx.handleAuxClick($event, conversation)"
    @contextmenu="onRowContextMenu"
  >
    <input
      v-if="ctx.selectionMode.value"
      type="checkbox"
      class="drawer-selection-check"
      tabindex="-1"
      :aria-label="`Select ${conversation.slug || 'conversation'}`"
      :checked="ctx.selectionIds.value.has(conversation.conversation_id)"
      :disabled="ctx.bulkBusy.value || !ctx.selectableIds.value.has(conversation.conversation_id)"
      @click.stop="ctx.toggleSelection($event, conversation)"
    />
    <div class="drawer-conversation-item-flex-container">
      <div class="drawer-conversation-header-row">
        <div class="drawer-conversation-item-flex-container">
          <input
            v-if="ctx.editingId.value === conversation.conversation_id"
            ref="renameInput"
            type="text"
            :value="ctx.editingSlug.value"
            class="conversation-title drawer-rename-input"
            @input="ctx.editingSlug.value = ($event.target as HTMLInputElement).value"
            @blur="ctx.handleRename(conversation.conversation_id)"
            @keydown="ctx.handleRenameKeyDown($event, conversation.conversation_id)"
            @click.stop
          />
          <div v-else-if="isDraft" class="conversation-title conversation-title-draft">
            {{ ctx.draftLabels.value[conversation.conversation_id] || "draft" }}
          </div>
          <div
            v-else
            class="conversation-title"
            :title="conversation.slug || undefined"
            @dblclick="
              !ctx.selectionMode.value &&
              !isPlaceholder &&
              ctx.handleStartRename($event, conversation)
            "
          >
            <em v-if="!conversation.slug">untitled</em>
            <template v-else>
              <template
                v-for="(seg, i) in highlightSearchMatches(conversation.slug, ctx.searchText.value)"
                :key="i"
              >
                <mark v-if="seg.mark" class="conversation-snippet-mark">{{ seg.text }}</mark>
                <template v-else>{{ seg.text }}</template>
              </template>
            </template>
          </div>
        </div>
        <span
          v-if="!busy && convState.turn_interrupted && !conversation.parent_conversation_id"
          class="drawer-interrupted-indicator"
          title="Interrupted — open to continue"
          aria-label="Conversation interrupted"
        />
        <!-- A short row's build status, from the drawer; and a draft's
             delete, on rows without the meta line that holds it. -->
        <slot />
        <div v-if="!full && deletable && !activityColumns" class="conversation-actions drawer-actions-row">
          <DeleteButton :conversation-id="conversation.conversation_id" />
        </div>
        <svg
          v-if="allTags.includes('pin')"
          class="conversation-pin"
          viewBox="0 0 16 16"
          role="img"
          :aria-label="ctx.t('pinned')"
        >
          <title>{{ ctx.t("pinned") }}</title>
          <path fill="currentColor" d="M4 1h8v2h-1v4l2 2v1H9l-1 6-1-6H3V9l2-2V3H4z" />
        </svg>
        <div
          class="drawer-row-end"
          :class="{ 'drawer-row-end-chapters': chapterSlot, 'priority-end': activityColumns }"
        >
          <CompactTime v-if="!isPlaceholder && (activityColumns || !mark)" :timestamp="conversation.updated_at" />
          <template v-if="!ctx.selectionMode.value && (inputAction || (ctx.showAttentionPopovers.value && mark === 'hourglass'))">
            <button
              v-if="inputAction"
              type="button"
              class="drawer-working-indicator wait-trigger input-trigger"
              :aria-label="`Open question: ${inputAction}`"
              :title="inputAction"
              @click="ctx.selectConversation(conversation, details?.input_sequence_id)"
              @auxclick.stop
            >
              <ActivityMark mark="input" aria-hidden="true" />
            </button>
            <AttentionDetails
              v-if="ctx.showAttentionPopovers.value && (mark === 'hourglass' || waits.length)"
              :conversation-id="conversation.conversation_id"
              :waits="waits"
              v-slot="{ open, toggle }"
            >
              <button
                type="button"
                class="wait-trigger"
                :class="inputAction ? 'parallel-wait' : 'drawer-working-indicator'"
                :aria-label="waits.length ? `Waiting on: ${waits.join(', ')}` : ctx.t('agentAwaitingWork')"
                aria-haspopup="dialog"
                :aria-expanded="open"
                @click="toggle"
                @auxclick.stop
              >
                <ActivityMark mark="hourglass" aria-hidden="true" data-testid="drawer-working-indicator" />
              </button>
            </AttentionDetails>
            <ActivityMark v-else-if="waits.length" mark="hourglass" class="parallel-wait" />
          </template>
          <template v-else-if="mark">
            <ActivityMark
              :mark="mark"
              :input-action="inputAction"
              class="drawer-working-indicator"
              data-testid="drawer-working-indicator"
              :title="ctx.t('agentIsWorking')"
            />
            <ActivityMark v-if="inputAction && waits.length" mark="hourglass" class="parallel-wait" />
          </template>

          <button
            v-if="pending && pending !== bulkDismissal && !ctx.selectionMode.value"
            type="button"
            class="undo-request"
            :disabled="pending.saving"
            title="Restore dismissed request"
            @click.stop="pending.undo"
          >
            Undo
          </button>

          <button
            v-if="chaptersAvailable"
            type="button"
            class="btn-icon-sm drawer-chapters-toggle"
            :aria-label="chaptersExpanded ? 'Hide chapters' : 'Show chapters'"
            :aria-expanded="chaptersExpanded"
            :aria-controls="
              chaptersExpanded ? `conversation-chapters-${conversation.conversation_id}` : undefined
            "
            v-tooltip.top="chaptersExpanded ? 'Hide chapters' : 'Show chapters'"
            @click.stop="chaptersExpanded = !chaptersExpanded"
            @auxclick.stop
          >
            <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                stroke-width="2"
                d="M4 6h16M8 12h12M8 18h12"
              />
            </svg>
          </button>
          <span v-else-if="chapterSlot" class="drawer-chapters-slot" aria-hidden="true" />
          <div class="conversation-actions drawer-actions-top">
            <DeleteButton
              v-if="activityColumns && !full && deletable"
              :conversation-id="conversation.conversation_id"
            />
            <NavActionsMenu
              v-else-if="hasActions"
              ref="actionsMenuRef"
              :items="actionsMenuItems"
              :label="ctx.t('actions')"
              testid="conversation-actions-menu"
            />
          </div>
        </div>
      </div>


      <ConversationThemes
        v-if="chaptersAvailable && chaptersExpanded"
        :id="`conversation-chapters-${conversation.conversation_id}`"
        :conversation-id="conversation.conversation_id"
        :conversation-slug="conversation.slug"
        :chapters="chapters"
        :search-text="ctx.searchText.value"
      />

      <!-- Tags / tag editor -->
      <div
        v-if="tagsEditing || (full && conversationTags.length > 0)"
        :ref="setTagEditorRefMaybe"
        :class="`conversation-tags${tagsEditing ? ' conversation-tags-editing' : ''}`"
        @click="tagsEditing ? $event.stopPropagation() : undefined"
      >
        <template v-for="tag in conversationTags" :key="tag">
          <span v-if="tagsEditing" class="conversation-tag conversation-tag-removable">
            <span class="conversation-tag-hash">#</span>
            <span class="conversation-tag-text">{{ tag }}</span>
            <button
              type="button"
              class="conversation-tag-remove"
              :aria-label="`${ctx.t('removeTag')} ${tag}`"
              v-tooltip.top="ctx.t('removeTag')"
              @click="ctx.handleRemoveTag(conversation, tag)"
            >
              ×
            </button>
          </span>
          <!-- Not editing: clicking a chip toggles it in the drawer's tag
               filter. While the editor is open the chips mean "remove". -->
          <button
            v-else
            type="button"
            :class="`conversation-tag conversation-tag-filterable${tagFiltered(tag) ? ' conversation-tag-filter-on' : ''}`"
            :title="`#${tag}`"
            :aria-pressed="tagFiltered(tag)"
            data-testid="conversation-tag-chip"
            :data-tag="tag"
            @click="onTagChipClick($event, tag)"
          >
            <span class="conversation-tag-hash">#</span>{{ tag }}
          </button>
        </template>
        <form v-if="tagsEditing" class="conversation-tag-inline-form" @submit.prevent="onTagSubmit">
          <span class="conversation-tag-hash">#</span>
          <input
            ref="tagInput"
            type="text"
            :value="ctx.tagInput.value"
            :placeholder="ctx.t('addTagPlaceholder')"
            class="conversation-tag-inline-input"
            autocomplete="off"
            autocapitalize="off"
            spellcheck="false"
            role="combobox"
            aria-autocomplete="list"
            :aria-expanded="tagMenuOpen"
            @input="onTagInput"
            @keydown="onTagInputKeyDown"
            @focus="onTagInputFocus"
            @blur="onTagInputBlur"
          />
          <!-- Suggestion dropdown, teleported out of the drawer's clipping
               overflow and pinned under the input. Mirrors the search box's
               `tag:` menu: substring matches, arrow/Enter selection, counts. -->
          <Teleport to="body">
            <div
              v-if="tagMenuOpen"
              class="tag-filter-menu tag-editor-menu"
              :style="tagMenuStyle"
              data-testid="tag-editor-menu"
              role="listbox"
              @mousedown.prevent
            >
              <div class="tag-filter-options scrollable">
                <button
                  v-for="(offer, i) in tagOffers"
                  :key="offer.tag"
                  type="button"
                  role="option"
                  :aria-selected="i === tagHighlightIndex"
                  :class="`tag-filter-option${i === tagHighlightIndex ? ' highlighted' : ''}`"
                  data-testid="tag-editor-option"
                  :data-tag="offer.tag"
                  @mousemove="tagHighlightIndex = i"
                  @click="chooseTagOffer(offer.tag)"
                >
                  <span class="tag-filter-option-name">
                    <span class="conversation-tag-hash">#</span>{{ offer.tag }}
                  </span>
                  <span class="tag-filter-option-count">{{ offer.count }}</span>
                </button>
              </div>
            </div>
          </Teleport>
        </form>
      </div>

      <!-- Preview / snippet; short rows are their title line alone. -->
      <div
        v-if="!short && convState.search_snippet"
        class="conversation-preview conversation-snippet"
        :title="stripSnippetMarks(convState.search_snippet)"
      >
        <template v-for="(seg, i) in renderSnippetSegments(convState.search_snippet)" :key="i">
          <mark v-if="seg.mark" class="conversation-snippet-mark">{{ seg.text }}</mark>
          <template v-else>{{ seg.text }}</template>
        </template>
      </div>
      <div
        v-else-if="!short && isDraft"
        class="conversation-preview"
        :title="draftText?.trim() || undefined"
      >
        {{ draftText?.trim() || "\u00a0" }}
      </div>
      <div v-else-if="!short" class="conversation-preview" :title="convState.preview || undefined">
        {{ convState.preview || "\u00a0" }}
      </div>

      <div v-if="full" class="conversation-meta">
        <PathText
          v-if="workingDirectory && ctx.groupBy.value !== 'cwd'"
          class="conversation-cwd"
          :text="workingDirectory.text"
          :title="workingDirectory.title"
        />
        <!-- Terminal count. Only shown when the conversation has more than
             one terminal pinned to it: a single terminal is the ordinary
             case and not worth a badge. -->
        <span
          v-if="!isDraft && !itemArchived && terminalCount > 1"
          class="conversation-terminal-count"
          v-tooltip.top="`${terminalCount} ${ctx.t('terminalsPinnedHere')}`"
          :aria-label="`${terminalCount} ${ctx.t('terminalsPinnedHere')}`"
        >
          <svg
            fill="none"
            stroke="currentColor"
            viewBox="0 0 24 24"
            class="conversation-terminal-count-icon"
          >
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M8 9l3 3-3 3m5 0h3M4 5h16a1 1 0 011 1v12a1 1 0 01-1 1H4a1 1 0 01-1-1V6a1 1 0 011-1z"
            />
          </svg>
          {{ terminalCount }}
        </span>
        <span
          v-if="!isDraft && !itemArchived && convState.running_background_jobs > 0"
          class="conversation-running-work"
          data-testid="conversation-running-work"
          :aria-label="taskTooltip(convState.running_background_jobs)"
          :title="taskTooltip(convState.running_background_jobs)"
        >
          <GearIcon class="conversation-running-work-gear" />
          {{ convState.running_background_jobs }}
        </span>
        <button
          v-if="showParticipantBadge"
          type="button"
          class="conversation-participant-badge"
          v-tooltip.focus.top="{ value: participantTooltipHtml, escape: false }"
          :aria-label="participantEmails.join(', ')"
          @click.stop="showParticipantTooltipOnTouch"
          @mouseenter="showParticipantTooltipOnHover"
          @mouseleave="hideParticipantTooltipOnHover"
        >
          <svg
            class="conversation-participant-badge-icon"
            fill="none"
            stroke="currentColor"
            viewBox="0 0 24 24"
            aria-hidden="true"
          >
            <path
              v-if="!currentUserParticipates"
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M16 21v-2a4 4 0 00-4-4H6a4 4 0 00-4 4v2M9 11a4 4 0 100-8 4 4 0 000 8"
            />
            <g v-else class="conversation-participant-badge-front-filled">
              <circle cx="9" cy="7" r="4" />
              <path d="M2 21v-2a7 7 0 0114 0v2z" />
            </g>
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M22 21v-2a4 4 0 00-3-3.87m-2-11.96a4 4 0 010 7.75"
            />
          </svg>
          {{ participantEmails.length }}
        </button>
        <button
          v-if="!isDraft && !itemArchived && hasSubagents"
          class="subagent-count-badge"
          v-tooltip.top="subagentBadgeTooltip"
          :aria-label="isExpanded ? ctx.t('collapseSubagents') : ctx.t('expandSubagents')"
          @click="ctx.toggleSubagents($event, conversation.conversation_id)"
        >
          <span
            v-if="runningSubagentCount > 0"
            class="working-indicator"
            data-testid="subagent-badge-running"
            aria-hidden="true"
          />
          <span class="drawer-subagent-count-badge-text">
            <template v-if="runningSubagentCount > 0">{{ runningSubagentCount }}/</template
            >{{ subagentCount }}
          </span>
          <svg
            fill="none"
            stroke="currentColor"
            viewBox="0 0 24 24"
            :class="`drawer-subagent-chevron ${isExpanded ? 'drawer-subagent-chevron-expanded' : 'drawer-subagent-chevron-collapsed'}`"
          >
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M9 5l7 7-7 7"
            />
          </svg>
        </button>
        <div v-if="deletable" class="conversation-actions drawer-actions-row">
          <DeleteButton :conversation-id="conversation.conversation_id" />
        </div>
      </div>

      <div
        v-if="full && convState.git_commit"
        :class="`conversation-git drawer-git-info ${isActive ? 'drawer-git-info-active' : ''}`"
      >
        <button
          type="button"
          v-tooltip.top="
            ctx.copiedConvId.value === conversation.conversation_id
              ? 'Copied!'
              : `Click to copy ${convState.git_commit}`
          "
          :aria-label="`Copy commit hash ${convState.git_commit}`"
          :class="`drawer-git-copy ${ctx.copiedConvId.value === conversation.conversation_id ? 'drawer-git-copy-copied' : ''}`"
          @click="
            ctx.handleCopyGitHash($event, convState.git_commit!, conversation.conversation_id)
          "
          @auxclick.stop
        >
          <svg
            v-if="ctx.copiedConvId.value === conversation.conversation_id"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            viewBox="0 0 24 24"
            aria-hidden="true"
          >
            <path stroke-linecap="round" stroke-linejoin="round" d="M5 12l4 4L19 6" />
          </svg>
          <WorkspaceActionIcon v-else action="gitGraph" />
        </button>
        <span
          v-if="convState.git_subject"
          :title="convState.git_subject"
          class="drawer-git-subject"
        >
          {{ convState.git_subject }}
        </span>
      </div>
    </div>

    <div v-if="itemArchived" class="conversation-actions drawer-actions-row-offset">
      <Button
        class="btn-icon-sm"
        text
        severity="secondary"
        size="small"
        v-tooltip.top="ctx.t('restore')"
        :aria-label="ctx.t('restore')"
        @click="ctx.handleUnarchive($event, conversation.conversation_id)"
      >
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="drawer-icon-size">
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            :stroke-width="2"
            d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
          />
        </svg>
      </Button>
      <DeleteButton :conversation-id="conversation.conversation_id" />
    </div>
  </div>

  <!-- Subagents -->
  <div
    v-if="full && !itemArchived && isExpanded && conversationSubagents.length > 0"
    class="subagent-list drawer-subagent-list"
  >
    <template v-for="sub in conversationSubagents" :key="sub.conversation_id">
      <div
        :class="`conversation-item subagent-item drawer-subagent-item-style ${sub.conversation_id === ctx.currentConversationId.value ? 'active' : ''}${ctx.seenIds.value !== null && !ctx.seenIds.value.has(sub.conversation_id) ? ' conversation-item-enter' : ''}`"
        role="link"
        tabindex="0"
        :aria-current="sub.conversation_id === ctx.currentConversationId.value ? 'page' : undefined"
        @keydown.enter.self.prevent="ctx.selectConversation(sub)"
        @click="onSubClick($event, sub)"
        @auxclick="ctx.handleAuxClick($event, sub)"
      >
        <div class="drawer-conversation-item-flex-container">
          <div class="drawer-conversation-header-row">
            <div class="drawer-conversation-item-flex-container">
              <div class="conversation-title" :title="sub.slug || undefined">
                <em v-if="!sub.slug">untitled</em>
                <template v-else>{{ sub.slug }}</template>
              </div>
            </div>
            <div class="drawer-row-end" :class="{ 'priority-end': activityColumns }">
              <CompactTime v-if="activityColumns || !ctx.activityMark(sub.conversation_id)" :timestamp="sub.updated_at" />
              <ActivityMark
                class="drawer-working-indicator"
                :mark="ctx.activityMark(sub.conversation_id)"
                :title="ctx.t('subagentIsWorking')"
              />
              <div class="drawer-actions-top" />
            </div>
          </div>
          <div class="conversation-preview" :title="sub.preview || undefined">
            {{ sub.preview || "\u00a0" }}
          </div>
          <div v-if="sub.running_background_jobs > 0" class="conversation-meta">
            <span
              class="conversation-running-work"
              data-testid="conversation-running-work"
              :aria-label="taskTooltip(sub.running_background_jobs)"
              :title="taskTooltip(sub.running_background_jobs)"
            >
              <GearIcon class="conversation-running-work-gear" />
              {{ sub.running_background_jobs }}
            </span>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import PathText from "./PathText.vue";
import {
  computed,
  defineComponent,
  h,
  inject,
  nextTick,
  onBeforeUnmount,
  ref,
  watch,
  type VNode,
} from "vue";
import Button from "primevue/button";
import AttentionDetails from "./AttentionDetails.vue";
import { bulkDismissal, pendingUndo } from "../composables/inputDismissals";
import NavActionsMenu from "./NavActionsMenu.vue";
import WorkspaceActionIcon from "./WorkspaceActionIcon.vue";
import type { Conversation, ConversationWithState } from "../../types";
import { isImeComposing } from "../../utils/imeComposing";
import { highlightSearchMatches } from "../../utils/searchHighlight";
import {
  DrawerCtxKey,
  parseTags,
  stripSnippetMarks,
  renderSnippetSegments,
} from "./conversationDrawerShared";
import { isTagSelected } from "../../utils/tagFilter";
import { perfCount } from "../../utils/perf";
import { COMPOSER_ROW_ID, ComposerPreviewKey } from "../../utils/composerRow";
import ActivityMark from "./ActivityMark.vue";
import GearIcon from "./GearIcon.vue";
import CompactTime from "./CompactTime.vue";
import ConversationThemes from "./ConversationThemes.vue";

const props = defineProps<{
  conversation: Conversation | ConversationWithState;

}>();

const ctx = inject(DrawerCtxKey)!;
const activityColumns = ctx.activityColumns;
const composerPreview = inject(ComposerPreviewKey, null);

const short = computed(() => ctx.rowSize.value === "short");
const full = computed(() => ctx.rowSize.value === "full");

const renameInput = ref<HTMLInputElement | null>(null);
const tagInput = ref<HTMLInputElement | null>(null);
const actionsMenuRef = ref<InstanceType<typeof NavActionsMenu> | null>(null);
const busy = computed(() => ctx.activity(props.conversation.conversation_id) !== null);
const mark = computed(() => ctx.activityMark(props.conversation.conversation_id));

const actionsMenuItems = computed(() => ctx.conversationActions(props.conversation));

const workingDirectory = computed(() => ctx.workingDirectory(props.conversation));
const convState = computed(() => props.conversation as ConversationWithState);
// Search results retain their snippet snapshot, not the current question.
const details = computed(() => ctx.waitDetails(props.conversation.conversation_id));
const pending = computed(() => pendingUndo(props.conversation.conversation_id, details.value?.input_sequence_id));
const inputAction = computed(() => mark.value === "input" ? details.value?.input_action : undefined);
const waits = computed(() =>
  mark.value === "hourglass" || mark.value === "input" ? details.value?.waiting_on ?? [] : [],
);


const participantSummaries = computed(() => {
  const values =
    (
      props.conversation as Conversation & {
        participants?: { email: string; message_count: number }[] | null;
      }
    ).participants ?? [];
  const byFolded = new Map<string, { email: string; message_count: number }>();
  for (const value of values) {
    const email = value.email.trim();
    if (email && !byFolded.has(email.toLowerCase())) {
      byFolded.set(email.toLowerCase(), { email, message_count: value.message_count });
    }
  }
  return [...byFolded.values()];
});
const participantEmails = computed(() => participantSummaries.value.map(({ email }) => email));
const currentUserParticipates = computed(() => {
  const current = window.__SHELLEY_INIT__?.user_email?.trim().toLowerCase();
  return !!current && participantEmails.value.some((email) => email.toLowerCase() === current);
});
const showParticipantBadge = computed(
  () =>
    ctx.showParticipantBadges.value &&
    participantEmails.value.length > 0 &&
    (participantEmails.value.length > 1 || !currentUserParticipates.value),
);
function escapeHTML(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}
function participantIdentityIcon(current: boolean): string {
  const className = current
    ? "conversation-participant-tooltip-identity conversation-participant-tooltip-identity-current"
    : "conversation-participant-tooltip-identity";
  const shapes = current
    ? '<circle cx="12" cy="7" r="4"></circle><path d="M4 22v-2a8 8 0 0116 0v2z"></path>'
    : '<circle cx="12" cy="7" r="4"></circle><path d="M4 22v-2a8 8 0 0116 0v2"></path>';
  return `<span class="${className}"><svg viewBox="0 0 24 24" aria-hidden="true">${shapes}</svg></span>`;
}
const participantTooltipHtml = computed(() => {
  const current = window.__SHELLEY_INIT__?.user_email?.trim().toLowerCase();
  const selected = new Set(ctx.selectedUsers.value.map((email) => email.trim().toLowerCase()));
  const rows = participantSummaries.value
    .slice()
    .sort(
      (left, right) =>
        right.message_count - left.message_count ||
        left.email.localeCompare(right.email, undefined, { sensitivity: "base" }),
    )
    .map(({ email, message_count }) => {
      const folded = email.toLowerCase();
      const escaped = escapeHTML(email);
      const label = selected.has(folded) ? `<strong>${escaped}</strong>` : escaped;
      const marker = participantIdentityIcon(!!current && folded === current);
      return `<span class="conversation-participant-tooltip-row">${marker}<span>${label}</span><span class="conversation-participant-tooltip-count">${message_count}</span></span>`;
    })
    .join("");
  return `<span class="conversation-participant-tooltip-list">${rows}</span>`;
});
const isDraft = computed(() => !!props.conversation.is_draft);
// Stands in for a conversation the server has yet to create: nothing to edit.
const isPlaceholder = computed(() => props.conversation.conversation_id === COMPOSER_ROW_ID);
const chapters = computed(() => ctx.chapterIndex.value[props.conversation.conversation_id] ?? []);
const chapterSlot = computed(() => ctx.searchOpen.value && !ctx.selectionMode.value);
const chaptersAvailable = computed(
  () =>
    !ctx.selectionMode.value &&
    !isDraft.value &&
    !isPlaceholder.value &&
    ctx.searchOpen.value &&
    chapters.value.length > 0 &&
    (!ctx.searchText.value.trim() ||
      ctx.chapterScores.value.has(props.conversation.conversation_id)),
);
const chaptersExpanded = ref(false);
watch(
  [() => ctx.searchOpen.value, () => ctx.searchText.value, () => !ctx.searchQuery.value.trim()],
  ([open, text]) => {
    chaptersExpanded.value = open && !!text.trim();
  },
  { immediate: true },
);
// A draft being typed here previews the composer, not the last autosave.
const draftText = computed(() =>
  composerPreview?.rowId.value === props.conversation.conversation_id
    ? composerPreview.text.value
    : props.conversation.draft,
);

const deletable = computed(
  () => isDraft.value && (!isPlaceholder.value || !!composerPreview?.leavable.value),
);

const isActive = computed(
  () => props.conversation.conversation_id === ctx.currentConversationId.value,
);
// An unread row's title is bold once it's the user's move. The open one's is
// too while the user's "Mark as unread" holds it.
const unread = computed(
  () =>
    (!isActive.value || !!convState.value.unread_at) &&
    !busy.value &&
    convState.value.unread &&
    !itemArchived.value &&
    !(convState.value.turn_interrupted && !props.conversation.parent_conversation_id),
);
const conversationSubagents = computed<ConversationWithState[]>(() =>
  isDraft.value ? [] : ctx.subagentsByParent.value[props.conversation.conversation_id] || [],
);
const subagentCount = computed(() =>
  isDraft.value ? 0 : conversationSubagents.value.length || convState.value.subagent_count || 0,
);
const hasSubagents = computed(() => subagentCount.value > 0);
// Live terminals pinned to this conversation. Badged only when > 1.
const terminalCount = computed(
  () => ctx.terminalCounts.value[props.conversation.conversation_id] ?? 0,
);
const runningSubagentCount = computed(
  () =>
    conversationSubagents.value.filter((agent) => ctx.workingIds.value.has(agent.conversation_id))
      .length,
);
function taskTooltip(count: number): string {
  return `${count} task${count === 1 ? "" : "s"} running`;
}
const subagentBadgeTooltip = computed(() => {
  const action = isExpanded.value ? ctx.t("hideSubagents") : ctx.t("showSubagents");
  return runningSubagentCount.value > 0
    ? `${action} (${runningSubagentCount.value}/${subagentCount.value} ${ctx.t("running")})`
    : action;
});
const isExpanded = computed(() =>
  ctx.expandedSubagents.value.has(props.conversation.conversation_id),
);
const itemArchived = computed(() => props.conversation.archived);
const hasActions = computed(
  () =>
    !ctx.selectionMode.value &&
    !isDraft.value &&
    !itemArchived.value &&
    !isPlaceholder.value &&
    actionsMenuItems.value.length > 0,
);
const isNew = computed(
  () =>
    !isDraft.value &&
    ctx.seenIds.value !== null &&
    !ctx.seenIds.value.has(props.conversation.conversation_id),
);
const allTags = computed(() => {
  perfCount("drawerRow.tags");
  return isDraft.value ? [] : parseTags(props.conversation);
});
const conversationTags = computed(() =>
  tagsEditing.value ? allTags.value : allTags.value.filter((tag) => tag !== "pin"),
);
const tagsEditing = computed(
  () => !isDraft.value && ctx.tagEditorId.value === props.conversation.conversation_id,
);
function tagFiltered(tag: string): boolean {
  return isTagSelected(ctx.selectedTags.value, tag);
}
function onTagChipClick(e: MouseEvent, tag: string) {
  // Don't let the click also select the conversation.
  e.stopPropagation();
  ctx.toggleTagFilter(tag);
}

function onRowClick(e: MouseEvent | KeyboardEvent) {
  // Let the click reach the document to close another icon's popover.
  if ((e.target as Element).closest(".wait-trigger")) return;
  if (ctx.selectionMode.value) {
    ctx.toggleSelection(e, props.conversation);
    return;
  }
  if (e instanceof MouseEvent && ctx.handleModifiedClick(e, props.conversation)) return;
  ctx.selectConversation(props.conversation);
}
function onSelectionSpace(e: KeyboardEvent) {
  if (!ctx.selectionMode.value) return;
  e.preventDefault();
  ctx.toggleSelection(e, props.conversation);
}
function onSubClick(e: MouseEvent, sub: Conversation) {
  if (ctx.handleModifiedClick(e, sub)) return;
  ctx.selectConversation(sub);
}

function onRowContextMenu(e: MouseEvent) {
  if (!hasActions.value) return;
  // Text fields (rename, tag editor) keep the browser's menu for paste etc.
  if ((e.target as Element).closest("input")) return;
  ctx.openContextMenu(e, props.conversation);
}

// Only one action menu at a time: a right-click menu closes this row's "…".
watch(ctx.contextMenuId, (id) => {
  if (id !== null) actionsMenuRef.value?.hide();
});

function dispatchParticipantTooltipFocus(target: EventTarget | null, type: "focus" | "blur") {
  if (target instanceof HTMLElement) target.dispatchEvent(new FocusEvent(type));
}
function showParticipantTooltipOnHover(event: MouseEvent) {
  dispatchParticipantTooltipFocus(event.currentTarget, "focus");
}
function showParticipantTooltipOnTouch(event: MouseEvent) {
  if (event.currentTarget instanceof HTMLElement) event.currentTarget.focus();
}
function hideParticipantTooltipOnHover(event: MouseEvent) {
  dispatchParticipantTooltipFocus(event.currentTarget, "blur");
}

// --- Tag editor dropdown ---------------------------------------------------
// The row's "Edit tags" input opens a suggestion dropdown, mirroring the
// search box's `tag:` menu: existing tags matching what's typed anywhere in
// their text (not just as a prefix), ranked best-first, each with its usage
// count. Arrow keys move the highlight; Enter commits the highlighted match
// (the best one, by default), or the typed text when it matches nothing.
const tagInputFocused = ref(false);
// Escape closes the menu without closing the editor; latched until the typed
// text changes so it does not immediately reopen on the next keystroke.
const tagMenuDismissed = ref(false);
const tagHighlightIndex = ref(0);

const tagOffers = computed(() =>
  tagsEditing.value ? ctx.matchTagOffers(props.conversation, ctx.tagInput.value) : [],
);
const tagMenuOpen = computed(
  () =>
    tagsEditing.value &&
    tagInputFocused.value &&
    !tagMenuDismissed.value &&
    tagOffers.value.length > 0,
);

// The menu is teleported to <body> (the drawer's overflow would clip it), so
// it is positioned in viewport coordinates under the input. Recomputed on
// open and whenever the drawer scrolls or the window resizes.
const menuRect = ref({ left: 0, top: 0, width: 0 });
const tagMenuStyle = computed(() => ({
  left: `${menuRect.value.left}px`,
  top: `${menuRect.value.top}px`,
  width: `${menuRect.value.width}px`,
}));
function updateMenuRect() {
  const el = tagInput.value;
  if (!el) return;
  const r = el.getBoundingClientRect();
  menuRect.value = { left: r.left, top: r.bottom + 4, width: Math.max(r.width, 160) };
}
watch(tagMenuOpen, (open) => {
  if (!open) {
    window.removeEventListener("scroll", updateMenuRect, true);
    window.removeEventListener("resize", updateMenuRect);
    return;
  }
  void nextTick(updateMenuRect);
  window.addEventListener("scroll", updateMenuRect, true);
  window.addEventListener("resize", updateMenuRect);
});
onBeforeUnmount(() => {
  window.removeEventListener("scroll", updateMenuRect, true);
  window.removeEventListener("resize", updateMenuRect);
});
// Keep the highlight in range as the offered set narrows.
watch(tagOffers, () => {
  if (tagHighlightIndex.value >= tagOffers.value.length) tagHighlightIndex.value = 0;
});

function onTagInput(e: Event) {
  ctx.tagInput.value = (e.target as HTMLInputElement).value;
  tagMenuDismissed.value = false;
  tagHighlightIndex.value = 0;
}
function onTagInputFocus() {
  tagInputFocused.value = true;
}
// A click on an option keeps focus (its @mousedown.prevent), so blurring means
// the field really lost focus: close the menu.
function onTagInputBlur() {
  tagInputFocused.value = false;
}
async function commitTag(tag: string) {
  await ctx.handleAddTag(props.conversation, tag);
  tagMenuDismissed.value = false;
  tagHighlightIndex.value = 0;
  await nextTick();
  tagInput.value?.focus();
}
function chooseTagOffer(tag: string) {
  void commitTag(tag);
}
// The form's submit path: Enter with the menu open commits the highlighted
// offer; otherwise it commits exactly what was typed (a brand-new tag).
async function onTagSubmit() {
  const best = tagMenuOpen.value ? tagOffers.value[tagHighlightIndex.value] : undefined;
  await commitTag(best ? best.tag : ctx.tagInput.value);
}
function onTagInputKeyDown(e: KeyboardEvent) {
  if (isImeComposing(e)) return;
  if (tagMenuOpen.value) {
    const n = tagOffers.value.length;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      tagHighlightIndex.value = (tagHighlightIndex.value + 1) % n;
      return;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      tagHighlightIndex.value = (tagHighlightIndex.value - 1 + n) % n;
      return;
    }
  }
  if (e.key === "Escape") {
    e.preventDefault();
    // Peel one layer: first the open menu, then the editor.
    if (tagMenuOpen.value) {
      tagMenuDismissed.value = true;
      return;
    }
    ctx.tagEditorId.value = null;
    ctx.tagInput.value = "";
  }
}

// Forward the active rename/tag-editor DOM refs up to the parent so its
// focus/select/outside-click logic can reach them (mirrors the React refs,
// which are bound only on the active row).
function setTagEditorRef(el: Element | null) {
  ctx.tagEditorRef.value = (el as HTMLElement) ?? null;
}
// Bound unconditionally; only writes the shared ref while this row is the
// active tag editor (and clears it back to null otherwise via the v-if).
const setTagEditorRefMaybe = (el: unknown) => {
  if (tagsEditing.value) setTagEditorRef((el as Element) ?? null);
};
watch(renameInput, (el) => {
  if (el) ctx.renameInputRef.value = el;
});
watch(tagInput, (el) => {
  if (el) ctx.tagInputRef.value = el;
});

// Inline delete button (mirrors renderDeleteButton). Defined as a render
// component so the confirm/trash markup isn't duplicated in template.
const DeleteButton = defineComponent({
  props: { conversationId: { type: String, required: true } },
  setup(p) {
    const checkIcon = () =>
      h(
        "svg",
        { fill: "none", stroke: "currentColor", viewBox: "0 0 24 24", class: "drawer-icon-size" },
        [
          h("path", {
            "stroke-linecap": "round",
            "stroke-linejoin": "round",
            "stroke-width": 2,
            d: "M5 13l4 4L19 7",
          }),
        ],
      );
    const xIcon = () =>
      h(
        "svg",
        { fill: "none", stroke: "currentColor", viewBox: "0 0 24 24", class: "drawer-icon-size" },
        [
          h("path", {
            "stroke-linecap": "round",
            "stroke-linejoin": "round",
            "stroke-width": 2,
            d: "M6 18L18 6M6 6l12 12",
          }),
        ],
      );
    const trashIcon = () =>
      h(
        "svg",
        { fill: "none", stroke: "currentColor", viewBox: "0 0 24 24", class: "drawer-icon-size" },
        [
          h("path", {
            "stroke-linecap": "round",
            "stroke-linejoin": "round",
            "stroke-width": 2,
            d: "M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16",
          }),
        ],
      );
    return () => {
      if (ctx.pendingDeleteId.value === p.conversationId) {
        return h(
          "div",
          {
            class: "drawer-delete-confirm",
            ref: (el: unknown) => (ctx.pendingDeleteRef.value = (el as HTMLElement) ?? null),
            onClick: (e: MouseEvent) => e.stopPropagation(),
            title: ctx.t("confirmDelete"),
          },
          [
            h("span", { class: "drawer-delete-confirm-label" }, ctx.t("confirmDeleteShort")),
            h(
              "button",
              {
                type: "button",
                class: "btn-icon-sm btn-danger drawer-delete-confirm-yes",
                title: ctx.t("delete_"),
                "aria-label": ctx.t("delete_"),
                onClick: (e: MouseEvent) => ctx.handleConfirmDelete(e, p.conversationId),
              },
              [checkIcon()],
            ),
            h(
              "button",
              {
                type: "button",
                class: "btn-icon-sm",
                title: ctx.t("cancel"),
                "aria-label": ctx.t("cancel"),
                onClick: (e: MouseEvent) => ctx.handleCancelDelete(e),
              },
              [xIcon()],
            ),
          ] as VNode[],
        );
      }
      return h(
        "button",
        {
          class: "btn-icon-sm btn-danger",
          title: ctx.t("deletePermanently"),
          "aria-label": ctx.t("delete_"),
          onClick: (e: MouseEvent) => ctx.handleDeleteClick(e, p.conversationId),
        },
        [trashIcon()],
      );
    };
  },
});
</script>

<style scoped>
.conversation-item {
  -webkit-user-select: none;
  user-select: none;
}

.conversation-item input {
  -webkit-user-select: text;
  user-select: text;
}

.conversation-pin {
  flex: none;
  width: 13px;
  height: 13px;
  opacity: 0.7;
  transform: rotate(45deg);
}

.conversation-item-unread .conversation-title {
  font-weight: 700;
}

.priority-end {
  --status-ink: #526471;
  --working-ink: #226d5a;
  display: grid;
  /* Undo, input, progress, age, chapters, menu. Unmarked rows only need the age. */
  grid-template-columns: auto 0 0 max-content auto auto;
  align-items: center;
}
.priority-end:has(> :is(.drawer-working-indicator, .parallel-wait)) {
  grid-template-columns: auto max-content 24px 1.875rem auto auto;
}
.dark .priority-end {
  --status-ink: var(--text-secondary);
  --working-ink: #7ed3b4;
}
.conversation-item.active .priority-end {
  --status-ink: white;
  --working-ink: white;
}
.priority-end > :is(.drawer-working-indicator, .parallel-wait, .conversation-time, .undo-request) {
  grid-row: 1;
  justify-self: center;
  margin-inline: 0;
}
.priority-end > .conversation-time {
  grid-column: 4;
  justify-self: end;
}
.priority-end > :is(.drawer-working-indicator, .parallel-wait) {
  grid-column: 3;
  color: var(--status-ink);
}
.priority-end > :is(.input-trigger, .activity-input) {
  grid-column: 2;
}
.priority-end > .activity-input {
  margin-inline: 4px 6px;
}
.priority-end > .activity-spinner {
  width: 12px;
  height: 12px;
  border-color: var(--working-ink);
  border-top-color: transparent;
  opacity: 1;
}
.priority-end > .undo-request {
  grid-column: 1;
  margin-inline-end: 8px;
}
.priority-end > :is(.drawer-chapters-toggle, .drawer-chapters-slot) {
  grid-area: 1 / 5;
}
.priority-end > .drawer-actions-top {
  grid-area: 1 / 6;
  min-height: 1.75rem;
  align-items: center;
  justify-content: center;
}
.undo-request {
  height: 1.75rem;
  font: 500 0.71875rem/1rem system-ui, sans-serif;
  color: inherit;
  padding: 0;
  background: none;
  border: none;
  cursor: pointer;
  text-decoration: underline;
  text-underline-offset: 3px;
}
.conversation-item.active .wait-trigger :deep(.activity-input) {
  box-shadow: none;
}
.wait-trigger {
  display: grid;
  place-items: center;
  width: 24px;
  height: 28px;
  margin-block: -6px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.wait-trigger :deep(.activity-input) {
  box-shadow: 0 0 0 1.25px #667687;
}
.wait-trigger:is(:hover, :focus-visible, [aria-expanded="true"]) {
  background: color-mix(in srgb, currentColor 14%, transparent);
}

.conversation-running-work {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  flex-shrink: 0;
  margin-left: auto;
  padding: 0 0.25rem;
  border-radius: 0.25rem;
  background: var(--bg-tertiary);
  color: var(--text-primary);
  font-size: var(--font-size-12);
  line-height: 1.4;
  white-space: nowrap;
}

.conversation-running-work-gear {
  width: 9px;
  height: 9px;
  flex-shrink: 0;
}

.conversation-terminal-count + .conversation-running-work,
.conversation-running-work + .conversation-participant-badge,
.conversation-running-work + .subagent-count-badge {
  margin-left: 0;
}

.conversation-item.active .conversation-running-work {
  background: rgba(255, 255, 255, 0.15);
  color: white;
}
</style>
