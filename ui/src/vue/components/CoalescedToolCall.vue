<!-- Vue port of the CoalescedToolCall inner component from ChatInterface.tsx.
     Dispatches a single tool call to its specialized component (TOOL_COMPONENTS),
     falling back to a generic running/completed card. Preserves the
     tool-running / tool-result-details class + testid contract. -->
<template>
  <div v-if="toolUseId" class="toc-tool-anchor" :data-tool-use-id="toolUseId"
    aria-hidden="true" @mount-tool="startedEager = true" />
  <component
    :is="toolComponent"
    v-if="toolComponent && mountSpecializedCard"
    v-bind="toolComponentProps"
  />
  <div
    v-else-if="toolComponent"
    ref="mountPlaceholderEl"
    :class="`tool-card-mount-placeholder tool-card-mount-placeholder--${placeholderKind}`"
    data-testid="tool-call-completed"
    :data-tool-name="toolName"
    :data-tool-use-id="toolUseId"
    role="group"
    :aria-label="`${toolName} tool result`"
  />

  <!-- Fallback: running state -->
  <div
    v-else-if="!hasResult && !toolInterrupted"
    class="message message-tool"
    data-testid="tool-call-running"
  >
    <div class="message-content">
      <div class="tool-running">
        <div class="tool-running-header">
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="chat-tool-icon">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z"
            />
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M15 12a3 3 0 11-6 0 3 3 0 016 0z"
            />
          </svg>
          <span class="tool-name">Tool: {{ toolName }}</span>
          <span class="tool-status-running">(running)</span>
        </div>
        <div class="tool-input">
          {{ typeof toolInput === "string" ? toolInput : JSON.stringify(toolInput, null, 2) }}
        </div>
        <RunningToolTime :start-time="toolInvokedAt" />
      </div>
    </div>
  </div>

  <!-- Fallback: completed state -->
  <div v-else class="message message-tool" data-testid="tool-call-completed">
    <div class="message-content">
      <details :class="`tool-result-details ${toolError ? 'error' : ''}`">
        <summary class="tool-result-summary">
          <div class="tool-result-meta">
            <div class="tool-result-primary flex space-x-2">
              <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="chat-tool-icon">
                <path
                  stroke-linecap="round"
                  stroke-linejoin="round"
                  :stroke-width="2"
                  d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z"
                />
                <path
                  stroke-linecap="round"
                  stroke-linejoin="round"
                  :stroke-width="2"
                  d="M15 12a3 3 0 11-6 0 3 3 0 016 0z"
                />
              </svg>
              <div class="generic-tool-result-summary">
                <div class="generic-tool-result-heading">
                  <span class="tool-result-name text-sm font-medium text-blue">{{ toolName }}</span>
                  <GenericToolWarning :tool-name="toolName" />
                </div>
                <span class="tool-result-status text-xs">{{ summary }}</span>
              </div>
            </div>
            <div class="tool-result-time">
              <span v-if="executionTime">{{ executionTime }}</span>
            </div>
          </div>
        </summary>
        <div class="tool-result-content">
          <div class="tool-result-section">
            <div class="tool-result-label">Input:</div>
            <div class="tool-result-data">
              <template v-if="toolInput">
                {{ typeof toolInput === "string" ? toolInput : JSON.stringify(toolInput, null, 2) }}
              </template>
              <span v-else class="text-secondary italic">No input data</span>
            </div>
          </div>
          <div :class="`tool-result-section output ${toolError ? 'error' : ''}`">
            <div class="tool-result-label">Output{{ toolError ? " (Error)" : "" }}:</div>
            <div class="space-y-2">
              <div v-for="(result, idx) in toolResult" :key="idx">
                <div v-if="result.Type === 2" class="whitespace-pre-wrap break-words">
                  {{ result.Text || "" }}
                </div>
                <div v-else class="text-secondary text-sm italic">
                  [Content type {{ result.Type }}]
                </div>
              </div>
            </div>
          </div>
        </div>
      </details>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, inject, watch } from "vue";
import { activeIframeKey } from "../composables/iframeVersions";
import type { LLMContent } from "../../types";
import { useNearViewport } from "../composables/nearViewport";
import { usePerfLifecycle } from "../composables/perfLifecycle";
import { useToolStreamingOutput } from "../composables/toolProgress";
import AudioTranscriptionTool from "./tools/AudioTranscriptionTool.vue";
import BashTool from "./tools/BashTool.vue";
import PatchTool from "./tools/PatchTool.vue";
import ScreenshotTool from "./tools/ScreenshotTool.vue";
import ReadImageTool from "./tools/ReadImageTool.vue";
import BrowserTool from "./tools/BrowserTool.vue";
import BrowserNavigateTool from "./tools/BrowserNavigateTool.vue";
import BrowserEvalTool from "./tools/BrowserEvalTool.vue";
import BrowserResizeTool from "./tools/BrowserResizeTool.vue";
import BrowserConsoleLogsTool from "./tools/BrowserConsoleLogsTool.vue";
import BrowserEmulateTool from "./tools/BrowserEmulateTool.vue";
import BrowserNetworkTool from "./tools/BrowserNetworkTool.vue";
import BrowserAccessibilityTool from "./tools/BrowserAccessibilityTool.vue";
import BrowserProfileTool from "./tools/BrowserProfileTool.vue";
import ReadCodeTool from "./tools/ReadCodeTool.vue";
import GenericToolWarning from "./tools/GenericToolWarning.vue";
import GenericTool from "./tools/GenericTool.vue";
import RunningToolTime from "./tools/RunningToolTime.vue";
import KeywordSearchTool from "./tools/KeywordSearchTool.vue";
import ChangeDirTool from "./tools/ChangeDirTool.vue";
import CompactInPlaceTool from "./tools/CompactInPlaceTool.vue";
import MessageParentTool from "./tools/MessageParentTool.vue";
import MessageUserTool from "./tools/MessageUserTool.vue";

import SlackSendTool from "./tools/SlackSendTool.vue";
import SubagentTool from "./tools/SubagentTool.vue";
import LLMOneShotTool from "./tools/LLMOneShotTool.vue";
import OutputIframeTool from "./tools/OutputIframeTool.vue";
import WebSearchTool from "./tools/WebSearchTool.vue";
import { toolCardPlaceholderKind } from "./toolCardMount";
import { MESSAGE_USER_TOOL, SLACK_TOOLS } from "../../utils/conversationView";

const props = defineProps<{
  toolName: string;
  toolInput?: unknown;
  toolResult?: LLMContent[];
  toolError?: boolean;
  toolInvokedAt?: string | null;
  toolStartTime?: string | null;
  toolEndTime?: string | null;
  hasResult?: boolean;
  toolInterrupted?: boolean;
  display?: unknown;
  toolResultMessageId?: string;
  onCommentTextChange?: (text: string) => void;
  toolUseId?: string;
  conversationId?: string;
}>();

// Completed inline specialized cards are the dominant mount cost in very large
// conversations. Keep a tiny geometry placeholder until the shared observer
// says the card is near the viewport. Cards that started running stay eager
// and never get torn down on completion.
const mountPlaceholderEl = ref<HTMLElement | null>(null);
const nearViewport = useNearViewport(mountPlaceholderEl);
const startedEager = ref(!props.hasResult);
if (props.toolName === "output_html" || props.toolName === "output_iframe") {
  const active = inject(activeIframeKey, null);
  if (active) watch(active, id => {
    // Keep the same frame after unpinning, even outside the viewport.
    if (id && id === props.toolUseId) startedEager.value = true;
  }, { immediate: true });
}
// message_user calls are the conversation itself in brief view, and Slack
// posts are the Assistant's side of its Slack threads; a placeholder would
// make every bubble pop in while scrolling.
const CHAT_TOOLS = new Set([MESSAGE_USER_TOOL, ...SLACK_TOOLS]);
const mountSpecializedCard = computed(
  () => startedEager.value || !props.hasResult || nearViewport.value || CHAT_TOOLS.has(props.toolName),
);

const placeholderKind = computed(() =>
  toolCardPlaceholderKind(props.toolName, props.toolInput, props.display),
);

// Streaming output is injected (see composables/toolProgress.ts) so that
// per-second progress events re-render only the running tool's card instead
// of invalidating a toolProgress prop on every rendered component.
const streamingOutput = useToolStreamingOutput(() => props.toolUseId);

// Component churn counters (see utils/perf.ts / the performance-hud flag).
usePerfLifecycle("toolCall");

// Map tool names to their specialized components (mirrors TOOL_COMPONENTS).
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const TOOL_COMPONENTS: Record<string, any> = {
  openai_audio_transcription: AudioTranscriptionTool,
  bash: BashTool,
  read_code: ReadCodeTool,
  patch: PatchTool,
  apply_patch: PatchTool,
  browser: BrowserTool,
  screenshot: ScreenshotTool,
  read_image: ReadImageTool,
  keyword_search: KeywordSearchTool,
  change_dir: ChangeDirTool,
  compact_in_place: CompactInPlaceTool,
  subagent: SubagentTool,
  message_parent: MessageParentTool,
  message_user: MessageUserTool,

  send_to_thread: SlackSendTool,
  send_to_channel: SlackSendTool,
  add_reaction: SlackSendTool,
  output_html: OutputIframeTool,
  output_iframe: OutputIframeTool,
  llm_one_shot: LLMOneShotTool,
  browser_emulate: BrowserEmulateTool,
  browser_network: BrowserNetworkTool,
  browser_accessibility: BrowserAccessibilityTool,
  browser_profile: BrowserProfileTool,
  web_search: WebSearchTool,
  browser_take_screenshot: ScreenshotTool,
  browser_navigate: BrowserNavigateTool,
  browser_eval: BrowserEvalTool,
  browser_resize: BrowserResizeTool,
  browser_recent_console_logs: BrowserConsoleLogsTool,
  browser_clear_console_logs: BrowserConsoleLogsTool,
};

const executionTime = computed(() => {
  if (props.toolInterrupted) return "";
  if (props.hasResult && props.toolStartTime && props.toolEndTime) {
    const diffMs = new Date(props.toolEndTime).getTime() - new Date(props.toolStartTime).getTime();
    return diffMs < 1000 ? `${diffMs}ms` : `${(diffMs / 1000).toFixed(1)}s`;
  }
  return "";
});

const toolComponent = computed(() =>
  (props.display as { kind?: string } | null)?.kind === "executable_tool"
    ? GenericTool
    : TOOL_COMPONENTS[props.toolName] || null,
);

const toolComponentProps = computed<Record<string, unknown>>(() => {
  const base: Record<string, unknown> = {
    toolInput: props.toolInput,
    isRunning: !props.hasResult && !props.toolInterrupted,
    toolResult: props.toolResult,
    hasError: props.toolError,
    executionTime: executionTime.value,
    toolInvokedAt: props.toolInvokedAt,
    display: props.display,
  };
  if (props.toolName === "patch" && props.onCommentTextChange) {
    base.onCommentTextChange = props.onCommentTextChange;
  }
  if (streamingOutput.value !== undefined) {
    base.streamingOutput = streamingOutput.value;
  }
  if (props.toolName === "subagent") {
    base.displayData = props.display;
  }
  if (props.toolName === "output_html" || props.toolName === "output_iframe") {
    base.toolUseId = props.toolUseId;
    base.toolName = props.toolName;
    base.conversationId = props.conversationId;
  }
  if (props.toolName === MESSAGE_USER_TOOL) {
    base.resultMessageId = props.toolResultMessageId;
    base.toolUseId = props.toolUseId;
    base.conversationId = props.conversationId;
  }
  if (toolComponent.value === SlackSendTool) {
    base.toolName = props.toolName;
  }
  if (toolComponent.value === GenericTool) {
    base.toolName = props.toolName;
    base.warnMissingUi = false;
  }
  return base;
});

const summary = computed(() => {
  const results = props.toolResult;
  if (!results || results.length === 0) return "No output";
  const first = results[0];
  if (first.Type === 2 && first.Text) {
    const text = first.Text.trim();
    if (text.length <= 50) return text;
    return text.substring(0, 47) + "...";
  }
  return `${results.length} result${results.length > 1 ? "s" : ""}`;
});
</script>
