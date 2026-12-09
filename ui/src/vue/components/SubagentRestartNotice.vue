<template>
  <div class="restart-notice" data-testid="subagent-restart-notice">
    <strong>Shelley notice</strong>
    <div v-if="resuming">Shelley restarted during this turn. Continuing from saved results.</div>
    <div v-else-if="nudge">
      You still owe your parent a final report. Continue the delegated task.
    </div>
    <div v-else-if="error">
      <ConversationSourceLink
        :source="{ conversationId: childId, slug: '', relationship: 'subagent' }"
      />
      {{ " stopped on an error before its final report:" }}
      <div class="restart-notice-error">{{ error }}</div>
    </div>
    <div v-else>
      {{ "Shelley restarted before " }}
      <ConversationSourceLink
        :source="{ conversationId: childId, slug: '', relationship: 'subagent' }"
      />
      {{ " sent a final report. Shelley couldn’t safely continue its turn automatically." }}
    </div>
  </div>
</template>

<script setup lang="ts">
import ConversationSourceLink from "./ConversationSourceLink.vue";

defineProps<{ childId: string; resuming: boolean; nudge: boolean; error: string }>();
</script>

<style scoped>
.restart-notice {
  padding: 0.5rem 0.75rem;
  border: 1px solid var(--p-surface-300, #d4d4d8);
  border-radius: 6px;
  color: var(--p-text-muted-color, #71717a);
  font-size: 0.85rem;
}
.restart-notice-error {
  margin-top: 0.25rem;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.restart-notice a {
  text-decoration: underline;
  overflow-wrap: anywhere;
}
</style>
