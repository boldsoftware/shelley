<!-- Status-bar content extracted from renderStatusContent() in
     ChatInterface.tsx. Rendered in the standalone status bar (desktop) and
     inline in the message input controls row (mobile). Preserves the
     status-* / context bar / agent-thinking contract. -->
<template>
  <!-- Archived -->
  <template v-if="currentConversation?.archived">
    <span v-if="currentConversation.moved_to" class="status-message truncate"
      >Moved to <a :href="currentConversation.moved_to">{{ currentConversation.moved_to }}</a></span
    >
    <template v-else>
      <span class="status-message">{{
        wording("This conversation is archived.", "This task is archived.")
      }}</span>
      <button class="status-button status-button-primary" @click="onUnarchive">Unarchive</button>
    </template>
  </template>

  <!-- Error, with the connection state beside it: the stream may be failing
       for the same reason (e.g. a full disk), so neither hides the other. -->
  <template v-else-if="error">
    <span
      v-if="streamStatus === 'disconnected'"
      class="status-message status-warning status-connection"
      >Disconnected</span
    >
    <span
      v-else-if="streamStatus === 'reconnecting'"
      class="status-message status-reconnecting status-connection"
    >
      Reconnecting<span class="reconnecting-dots">...</span>
    </span>
    <span :class="['status-message', models.length === 0 ? 'status-no-models' : 'status-error']">{{
      error
    }}</span>
    <button class="status-button status-button-text" @click="onClearError">
      <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
        <path
          stroke-linecap="round"
          stroke-linejoin="round"
          :stroke-width="2"
          d="M6 18L18 6M6 6l12 12"
        />
      </svg>
    </button>
  </template>

  <!-- Disconnected -->
  <template v-else-if="streamStatus === 'disconnected'">
    <span class="status-message status-warning">Disconnected</span>
  </template>

  <!-- Reconnecting -->
  <template v-else-if="streamStatus === 'reconnecting'">
    <span class="status-message status-reconnecting">
      Reconnecting<span class="reconnecting-dots">...</span>
    </span>
  </template>

  <!-- Open conversation: working, interrupted, or ready. One container, so
       the running-work counts and readout stay mounted (an open popover
       included) as the turn starts and ends; a job exiting starts one. -->
  <div
    v-else-if="conversationId && (activity || interrupted || !currentConversation?.is_draft)"
    class="status-bar-active"
  >
    <template v-if="activity">
      <AnimatedWorkingStatus data-testid="agent-thinking" />
      <button
        v-if="agentWorking"
        :disabled="cancelling"
        class="status-stop-button"
        v-tooltip.top="'Stop'"
        :aria-label="cancelling ? 'Cancelling...' : 'Stop'"
        @click="onCancel"
      >
        <svg viewBox="0 0 24 24" fill="currentColor">
          <rect x="6" y="6" width="12" height="12" rx="1" />
        </svg>
        <span class="status-stop-label">{{ cancelling ? "Cancelling..." : "Stop" }}</span>
      </button>
      <ActivityMark v-else-if="activity === 'work'" mark="hourglass" />
      <span v-else class="working-indicator" title="Background work running" aria-hidden="true" />
    </template>
    <div
      v-else-if="interrupted"
      class="status-interrupted-group"
      data-testid="conversation-interrupted"
    >
      <span class="status-message">{{
        wording("Conversation Interrupted", "Turn interrupted")
      }}</span>
      <button
        type="button"
        class="status-button status-interrupted-button"
        :disabled="resumingInterrupted"
        data-testid="resume-interrupted-button"
        v-tooltip.top="'Retries the interrupted turn. An unfinished tool may run again.'"
        @click="onResumeInterrupted"
      >
        {{ resumingInterrupted ? "Continuing…" : "Continue" }}
      </button>
    </div>
    <!-- The Assistant isn't tied to a host or directory: no "Ready on", no cwd. -->
    <span v-else-if="!isAssistant" class="status-message status-ready">
      <span class="hide-on-mobile">Ready on </span>{{ hostname }}
    </span>
    <template v-if="contexts.length && conversationId && !interrupted">
      <button
        type="button"
        class="selection-chip"
        :popovertarget="contextId"
        :aria-label="`Inspect context for next message (${contexts.length})`"
        @click="positionContext"
      >
        <svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
          <path d="M2 6V3q0-1 1-1h3m4 0h3q1 0 1 1v3m0 4v3q0 1-1 1h-3m-4 0H3q-1 0-1-1v-3"/>
          <circle cx="8" cy="8" r="2" fill="currentColor" stroke="none"/>
        </svg>
        <span class="hide-on-mobile truncate">{{ contexts[0][1].context.source }}</span>
        <span :class="{ 'hide-on-desktop': contexts.length === 1 }">{{ contexts.length }}</span>
      </button>
      <div :id="contextId" ref="contextPanel" popover="auto" class="context-panel">
        <small>Next message only</small>
        <div v-for="[key, entry] in contexts" :key="key">
          <button type="button" :aria-label="`Remove context from ${entry.context.source}`"
            @click="setAppContext(conversationId, key, null)">×</button>
          <strong>{{ entry.context.source }}</strong>
          <pre>{{ entry.context.text }}</pre>
        </div>
      </div>
    </template>
    <StatusReadout
      v-bind="readoutProps"
      :cwd="isAssistant ? undefined : cwd"
      :conversation-id="conversationId"
      :agent-working="agentWorking"
    />
  </div>

  <!-- New conversation or draft. Phones stack the fields under labels of
       their own; desktop keeps them in a row. -->
  <div v-else class="status-bar-new-conversation">
    <div class="status-field status-field-model">
      <span class="status-field-label hide-on-desktop">{{ t("modelLabel") }}</span>
      <ModelPicker
        :models="models"
        :selected-model="selectedModel"
        :thinking-level="thinkingLevel"
        :disabled="sending"
        :refreshing="refreshingModels"
        :knob="knob"
        @select-model="onSelectModel"
        @select-combination="onSelectCombination"
        @thinking-change="onThinkingChange"
        @manage-models="onManageModels"
        @refresh-models="onRefreshModels"
      />
    </div>
    <!-- With projects, the project takes the directory's place: a project's
         conversation starts in the project's directory. -->
    <div v-if="!isAssistant && projects.length" class="status-field status-field-project">
      <span class="status-field-label">{{ t("projectLabel") }}</span>
      <Select
        :model-value="project || NO_PROJECT"
        :options="projectOptions"
        option-label="label"
        option-value="value"
        :disabled="sending"
        size="small"
        :dt="projectPickerDt"
        class="project-picker"
        :pt="{ overlay: { class: 'project-picker-panel' } }"
        :aria-label="t('project')"
        append-to="body"
        @update:model-value="(v: string) => onSelectProject(v === NO_PROJECT ? '' : v)"
      />
    </div>
    <ProjectVMSetup v-if="chosenProject?.vm" :vm="chosenProject.vm" />
    <div
      v-if="!isAssistant && !chosenProject"
      :class="`status-field status-field-cwd${cwdError ? ' status-field-error' : ''}`"
      v-tooltip.top="cwdError || 'Working directory for file operations'"
    >
      <span class="status-field-label">{{ t("dirLabel") }}</span>
      <button
        :class="`status-chip${cwdError ? ' status-chip-error' : ''}`"
        :disabled="sending"
        @click="onOpenDirectoryPicker"
      >
        <span class="status-chip-text ellipsize-start"
          ><bdi>{{ tildifyPath(selectedCwd) || "(no cwd)" }}</bdi></span
        >
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, useId } from "vue";
import { pendingContexts, setAppContext } from "../../services/appContext";
import { useFeatureFlag } from "../composables/featureFlags";
import type { Conversation, Message, Model } from "../../types";
import type { Activity } from "../../utils/workingConversations";
import type { OtherUsageRow, UsageEntry } from "../../utils/tokenCostGraph";
import { tildifyPath } from "../../utils/tildify";
import { useI18n } from "../composables/i18n";
import { wording } from "../../utils/workspaceMode";
import type { ThinkingLevel } from "./thinkingLevel";
import type { SettingsKnob } from "../composables/profiles";
import ActivityMark from "./ActivityMark.vue";
import AnimatedWorkingStatus from "./AnimatedWorkingStatus.vue";
import ModelPicker from "./ModelPicker.vue";
import Select from "primevue/select";
import { statusPickerDt } from "./statusPickerDt";
import ProjectVMSetup from "./ProjectVMSetup.vue";
import type { Project } from "../../services/workspace";
import StatusReadout from "./StatusReadout.vue";

const htmlViews = useFeatureFlag("html-views");
const contexts = computed(() => htmlViews.value ? [...(pendingContexts(props.conversationId) ?? [])] : []);
const contextId = useId();
const contextPanel = ref<HTMLElement>();
function positionContext(event: MouseEvent) {
  const rect = (event.currentTarget as HTMLElement).getBoundingClientRect();
  const style = contextPanel.value!.style;
  style.left = `${Math.max(8, Math.min(rect.left, innerWidth - 348))}px`;
  style.bottom = `${innerHeight - rect.top + 6}px`;
}

const props = defineProps<{
  currentConversation?: Conversation;
  conversationId: string | null;
  streamStatus: "connected" | "reconnecting" | "disconnected";
  error: string | null;
  agentWorking: boolean;
  activity: Activity | null;
  interrupted: boolean;
  resumingInterrupted: boolean;
  cancelling: boolean;
  selectedCwd: string;
  /** Projects a new conversation can start in, none outside workspace mode. */
  projects: Project[];
  /** The chosen project, "" for none. */
  project: string;
  onSelectProject: (name: string) => void;
  contextWindowSize: number;
  maxContextTokens: number;
  usageIncomplete: boolean;
  usageEntries: UsageEntry[];
  otherUsageRows: OtherUsageRow[];
  messages: Message[];
  hostname: string;
  models: Model[];
  selectedModel: string;
  sending: boolean;
  refreshingModels: boolean;
  thinkingLevel: ThinkingLevel;
  /** Profiles and tools, for whichever picker shows. */
  knob: SettingsKnob;
  cwdError: string | null;
  /** The workspace Assistant, which hides the host and cwd readouts. */
  isAssistant?: boolean;
  // callbacks
  onUnarchive: () => void;
  onClearError: () => void;
  onCancel: () => void;
  onResumeInterrupted: () => void;
  onCompactInPlace: () => Promise<void> | void;
  compactInPlaceBusy?: boolean;
  contextNudges?: boolean;
  onSelectModel: (model: string) => void;
  onSelectCombination: (model: string, level: Exclude<ThinkingLevel, "default"> | null) => void;
  /** Model / reasoning-level picks from the status readout, which only renders
   *  for an existing conversation — different operations from onSelectModel and
   *  onThinkingChange, which are client-side only (see changeConversationSettings
   *  in ChatInterface). */
  onSwitchConversationModel: (model: string) => void;
  onSwitchConversationCombination: (
    model: string,
    level: Exclude<ThinkingLevel, "default"> | null,
  ) => void;
  onSwitchConversationThinkingLevel: (level: ThinkingLevel) => void;
  onManageModels: () => void;
  onRefreshModels: () => void;
  onThinkingChange: (level: ThinkingLevel) => void;
  onOpenDirectoryPicker: () => void;
  /** Told before the context usage popup opens, so ChatInterface can start
   *  computing the cost graph's usage entries (see usageWanted there). */
  onUsageNeeded: () => void;
}>();

const { t } = useI18n();

const chosenProject = computed(() => props.projects.find((p) => p.name === props.project));
// PrimeVue's Select shows "" as no selection, so No project has a value of
// its own.
const NO_PROJECT = "\0";
// The model picker pads its own option markup; these options are plain text.
const projectPickerDt = {
  ...statusPickerDt,
  option: { ...statusPickerDt.option, padding: "0.375rem 0.75rem" },
};
const projectOptions = computed(() => [
  { label: t("noProject"), value: NO_PROJECT },
  ...props.projects.map((p) => ({ label: p.name, value: p.name })),
]);
// The conversation's cwd once saved, the picked one while it is still a draft.
const cwd = computed(() => props.currentConversation?.cwd || props.selectedCwd);

// Props bundle for the two StatusReadout call sites (idle and agent-working
// branches). Everything here is identical between them; the branch-specific
// bits are passed separately at each site.
const readoutProps = computed(() => ({
  contextWindowSize: props.contextWindowSize,
  maxContextTokens: props.maxContextTokens,
  usageIncomplete: props.usageIncomplete,
  usageEntries: props.usageEntries,
  otherUsageRows: props.otherUsageRows,
  messages: props.messages,
  models: props.models,
  selectedModel: props.selectedModel,
  thinkingLevel: props.thinkingLevel,
  refreshingModels: props.refreshingModels,
  onCompactInPlace: props.onCompactInPlace,
  compactInPlaceBusy: props.compactInPlaceBusy,
  contextNudges: props.contextNudges,
  onUsageNeeded: props.onUsageNeeded,
  // The readout's cwd segment. Same picker as the composer's cwd chip, but for
  // a conversation that already exists, where the pick has to go through the
  // server (see applyPickedCwd in ChatInterface).
  onChangeConversationCwd: props.onOpenDirectoryPicker,
  onSwitchConversationModel: props.onSwitchConversationModel,
  onSwitchConversationCombination: props.onSwitchConversationCombination,
  onSwitchConversationThinkingLevel: props.onSwitchConversationThinkingLevel,
  onManageModels: props.onManageModels,
  onRefreshModels: props.onRefreshModels,
  knob: props.knob,
}));
</script>
