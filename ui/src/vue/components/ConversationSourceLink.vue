<!-- Link to the conversation a message came from, labelled with its current
     slug. Names arrive asynchronously and can change; the href always uses the
     stable conversation ID. -->
<template>
  <a :href="`/c/${encodeURIComponent(source.conversationId)}`" :title="title" @click="open">{{
    slug
  }}</a>
  <span v-if="profile && profile !== 'Default'" class="sender-profile msg-modelchange-chip msg-modelchange-to">+{{ profile }}</span>
</template>

<script setup lang="ts">
import { computed, inject } from "vue";
import type { ConversationMessageSource } from "../../utils/messageSource";
import { ConversationsListKey, navigateToConversationSlug } from "../composables/subagentLive";

// The relationship is absent when the sender is neither the parent nor a
// subagent of the conversation the message is in.
const props = defineProps<{
  source: Omit<ConversationMessageSource, "relationship"> & {
    relationship?: ConversationMessageSource["relationship"];
  };
}>();
const title = computed(() => {
  switch (props.source.relationship) {
    case "parent":
      return "Open parent conversation";
    case "subagent":
      return "Open subagent conversation";
  }
  return "Open conversation";
});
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
