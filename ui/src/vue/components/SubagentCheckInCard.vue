<!-- A subagent check-in: Shelley's note to the agent that a subagent it
     waits on has been silent mid-turn for long. A tool card with the note's
     first line, expanding into the note in full. The same card renders
     persisted and queued check-ins. -->
<template>
  <div class="tool" data-testid="subagent-check-in-card">
    <div class="tool-header" @click="isExpanded = !isExpanded">
      <div class="tool-summary">
        <span class="tool-emoji">⏰</span>
        <span class="tool-tag">check-in</span>
        <span class="tool-command" data-testid="subagent-check-in-headline">{{ firstLine }}</span>
      </div>
      <button
        class="tool-toggle"
        :aria-label="isExpanded ? 'Collapse' : 'Expand'"
        :aria-expanded="isExpanded"
      >
        <ToolChevron :expanded="isExpanded" />
      </button>
    </div>
    <div v-if="isExpanded" class="tool-details">
      <div class="tool-section">
        <div class="tool-label">Subagent: <ConversationSourceLink :source="subagent" /></div>
      </div>
      <div class="tool-section">
        <div class="tool-label">Message to the agent:</div>
        <div class="tool-code">{{ text }}</div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import type { ConversationMessageSource, SubagentCheckInSource } from "../../utils/messageSource";
import ConversationSourceLink from "./ConversationSourceLink.vue";
import ToolChevron from "./tools/ToolChevron.vue";

const props = defineProps<{ source: SubagentCheckInSource; text: string }>();

const isExpanded = ref(false);
const firstLine = computed(() => props.text.trim().split(/\r?\n/)[0]);
const subagent = computed<ConversationMessageSource>(() => ({
  conversationId: props.source.subagentId,
  slug: props.source.slug,
  relationship: "subagent",
}));
</script>
