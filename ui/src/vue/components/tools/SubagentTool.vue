<!-- subagent tool.

     Header: the subagent's slug, its model as a muted tag, and the first line
     of the prompt, laid out like the bash card's command line.

     Live view: while the subagent is working (per the conversation list's
     authoritative working flag, injected from App via subagentLive), a strip
     under the header shows what it's doing right now — streaming text tail,
     running tool headline, or last-message preview — sourced from the same
     /api/stream2 events the rest of the UI already receives. Clicking the
     strip opens the subagent conversation.

     Subagent navigation: the React original navigates client-side by pushing
     `/c/{slug}` onto window.history and dispatching a popstate event (no parent
     callback prop). This port replicates that behavior verbatim in onLinkClick;
     it does not introduce a new prop or emit. -->
<template>
  <ToolCard emoji="⚡" summary-class="subagent-summary" :complete="complete" :is-running="isRunning" :tool-invoked-at="toolInvokedAt">
    <template #summary>
      <div class="subagent-body">
        <div class="subagent-meta">
          <span class="tool-command subagent-tool-slug">{{ slug }}</span>
          <span v-if="!isDefault" class="msg-modelchange-chip msg-modelchange-to" :title="`Profile: ${profile}`">+{{ profile }}</span>
          <span v-if="model" class="tool-tag">{{ model }}</span>
        </div>
        <span class="tool-command">{{ firstLine }}</span>
      </div>
    </template>

    <template #always>
      <SubagentLiveStrip v-if="showLive" :slug="liveSlug" :activity="activity" />
    </template>

    <div class="tool-section">
      <div class="tool-label">
        Prompt to '{{ slug }}':
        <span v-if="!isDefault" class="tool-badge subagent-profile-badge">Profile: {{ profile }}</span>
        <span v-if="dispatchedModel" class="tool-badge subagent-model-badge">{{ dispatchedModel }}</span>
      </div>
      <div class="tool-code">{{ prompt || "(no prompt)" }}</div>
    </div>

    <div v-if="complete" class="tool-section">
      <div class="tool-label">
        {{ hasError ? "Assignment failed" : "Assignment accepted" }}:
        <span v-if="executionTime" class="tool-time">{{ executionTime }}</span>
      </div>
      <div :class="`tool-code ${hasError ? 'error' : ''}`">
        {{ resultText }}
      </div>
    </div>

    <div v-if="displayData?.conversation_id" class="tool-section">
      <div class="tool-label">Conversation:</div>
      <div class="tool-code">
        <a :href="`/c/${liveSlug}`" class="subagent-link" @click="onLinkClick">
          View subagent conversation →
        </a>
      </div>
    </div>
  </ToolCard>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { useSubagentLive, navigateToConversationSlug } from "../../composables/subagentLive";
import SubagentLiveStrip from "../SubagentLiveStrip.vue";
import ToolCard from "./ToolCard.vue";
import { toolComplete, type ToolProps } from "./toolProps";

interface SubagentInput {
  slug?: string;
  prompt?: string;
  model?: string;
  profile?: string;
}

const props = defineProps<
  ToolProps & { displayData?: { slug?: string; conversation_id?: string; model?: string; profile?: string } }
>();

const input = computed<SubagentInput>(() =>
  typeof props.toolInput === "object" && props.toolInput !== null
    ? (props.toolInput as SubagentInput)
    : {},
);

// Prefer the display data's slug: the server may have suffixed the requested
// slug for uniqueness, and displayData carries the actual one.
const slug = computed(() => props.displayData?.slug || input.value.slug || "subagent");
const prompt = computed(() => input.value.prompt || "");

// Live subagent state (working flag + current activity), joined from the
// conversation list + messageStore via the injected app context.
const { conv, working, activity } = useSubagentLive(
  // A rejected assignment has no child; its requested slug may already be working.
  computed(() => props.hasError ? "" : slug.value),
  computed(() => props.displayData?.conversation_id),
);
const profile = computed(() => {
  if (props.displayData?.profile !== undefined) return props.displayData.profile;
  if (input.value.profile) return input.value.profile;
  if (!props.displayData?.conversation_id || !conv.value?.conversation_options) return "";
  try {
    return JSON.parse(conv.value.conversation_options)?.subagent_profile || "";
  } catch {
    return "";
  }
});
const isDefault = computed(() => !profile.value || profile.value === "Default");
const model = computed(() => {
  if (!isDefault.value) return input.value.model || "";
  return props.displayData?.model || input.value.model || conv.value?.model || "";
});
const dispatchedModel = computed(() => props.displayData?.model || model.value);
// The subagent keeps working after this tool call completes (the call only
// acknowledges dispatch), so the strip keys off the conversation's working flag, not the tool-call state.
const showLive = computed(() => working.value || (!!props.isRunning && !!conv.value));
const liveSlug = computed(() => conv.value?.slug || slug.value);

// Extract result text
const resultText = computed(
  () =>
    props.toolResult
      ?.filter((r) => r.Type === 2) // ContentTypeText
      .map((r) => r.Text)
      .join("\n") || "",
);

const firstLine = computed(() => prompt.value.trim().split(/\r?\n/)[0]);
const complete = computed(() => toolComplete(props));

function onLinkClick(e: MouseEvent) {
  // Let the browser handle cmd/ctrl/shift/middle-click (open in new tab/window).
  if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  // Navigate to the subagent conversation
  navigateToConversationSlug(liveSlug.value);
}
</script>

<style scoped>
.subagent-body, .subagent-meta {
  display: flex;
  align-items: baseline;
  min-width: 0;
}
.subagent-body { flex: 1; flex-wrap: wrap; gap: .15rem .6rem; }
.subagent-meta { max-width: 100%; gap: .45rem; }
.subagent-meta > *, .subagent-body > .tool-command {
  min-width: 0; overflow: hidden; white-space: nowrap; text-overflow: ellipsis;
}
.subagent-meta .subagent-tool-slug { flex: 0 2 auto; }
.subagent-meta .msg-modelchange-chip { flex-shrink: 0; max-width: 50%; }
.subagent-meta .tool-tag { flex: 0 1 auto; }
.subagent-body > .tool-command { flex: 1 1 20rem; }
</style>
