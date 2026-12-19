<!-- Sub-component of Message.vue. Renders the notice recorded when Shelley
     renamed the conversation after its first turn (see AutoRenameConversation): the
     old name and the new one, in the same compact shape as the cwd change
     notice. -->
<template>
  <div class="message message-gitinfo msg-rename" data-testid="message-rename">
    <span>
      <span aria-hidden="true">🏷️</span> renamed
      <code class="msg-rename-name">{{ notice.from }}</code>
      <span class="msg-rename-arrow" aria-hidden="true">→</span>
      <code class="msg-rename-name">{{ notice.to }}</code>
    </span>
  </div>
</template>

<script setup lang="ts">
import { computed } from "vue";
import type { Message as MessageType } from "../../types";
import { renameNotice } from "../../types";

const props = defineProps<{ message: MessageType }>();

const notice = computed(() => renameNotice(props.message) || { from: "", to: "" });
</script>

<style scoped>
.msg-rename {
  align-items: center;
  gap: 0.2em;
  font-style: normal;
  white-space: normal;
  text-align: center;
}

.msg-rename-arrow {
  color: var(--text-secondary);
}

.msg-rename-name {
  font-family: var(--font-mono);
  font-size: var(--font-size-13);
  padding: 0.1em 0.4em;
  border-radius: 4px;
  background: var(--code-bg);
  color: var(--text-primary);
  display: inline-block;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: bottom;
}
</style>
