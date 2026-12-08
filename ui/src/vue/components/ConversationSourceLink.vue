<!-- Link to the conversation a message came from, labelled with its current
     slug. Names arrive asynchronously and can change; the href always uses the
     stable conversation ID. -->
<template>
  <a
    :href="`/c/${encodeURIComponent(source.conversationId)}`"
    :title="
      source.relationship === 'parent' ? 'Open parent conversation' : 'Open subagent conversation'
    "
    @click="open"
    >{{ slug }}</a
  >
  <span v-if="profile && profile !== 'Default'" class="sender-profile msg-modelchange-chip msg-modelchange-to">+{{ profile }}</span>
</template>

<script setup lang="ts">
import { computed, inject } from "vue";
import type { ConversationMessageSource } from "../../utils/messageSource";
import { ConversationsListKey, navigateToConversationSlug } from "../composables/subagentLive";

const props = defineProps<{ source: ConversationMessageSource }>();
const conversations = inject(ConversationsListKey, null);
const sender = computed(() => conversations?.value.find((c) => c.conversation_id === props.source.conversationId));
const slug = computed(() => sender.value?.slug || props.source.slug || props.source.conversationId);
const profile = computed(() => {
  if (props.source.relationship !== "subagent") return "";
  try { return JSON.parse(sender.value?.conversation_options || "{}")?.subagent_profile; }
  catch { return ""; }
});

function open(event: MouseEvent) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0)
    return;
  event.preventDefault();
  navigateToConversationSlug(encodeURIComponent(props.source.conversationId));
}
</script>
<style scoped>
.sender-profile { margin-inline-start: .4em; max-width: 100%; white-space: normal; overflow-wrap: anywhere; }
</style>
