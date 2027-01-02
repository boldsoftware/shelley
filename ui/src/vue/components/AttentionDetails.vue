<template>
  <slot :open="open" :toggle="toggle" />
  <Popover
    ref="popover"
    :pt="{ root: { 'aria-label': 'Conversation status' } }"
    @show="open = true"
    @hide="open = false"
  >
    <div class="wait-details">
      <div v-if="messageText" class="source-message">
        <MarkdownContent :text="messageText" />
      </div>
      <strong v-else>{{ waits.length ? "Waiting on" : t("agentAwaitingWork") }}</strong>
      <template v-if="waits.length">
        <div v-if="messageText" class="heading">
          Waiting on
        </div>
        <p v-if="waits.length === 1">{{ waits[0] }}</p>
        <ul v-else>
          <li v-for="(reason, i) in waits" :key="i">{{ reason }}</li>
        </ul>
      </template>
    </div>
  </Popover>
</template>

<script setup lang="ts">
import { ref, watch } from "vue";
import Popover from "primevue/popover";
import { api } from "../../services/api";
import { llmData } from "../../utils/llmData";
import { useI18n } from "../composables/i18n";
import MarkdownContent from "./MarkdownContent.vue";

const { t } = useI18n();
const props = defineProps<{
  conversationId: string;
  waits: string[];
}>();
const popover = ref<InstanceType<typeof Popover> | null>(null);
const open = ref(false);
const messageText = ref("");
watch(open, async (visible, _, onCleanup) => {
  if (!visible) return;
  let closed = false;
  onCleanup(() => { closed = true; });
  messageText.value = "";
  try {
    const source = (await api.getConversationTail(props.conversationId, 16)).messages
      ?.slice().reverse().find((m) => m.type === "agent");
    if (closed || source?.type !== "agent") return;
    messageText.value = (llmData(source)?.Content ?? [])
      .filter((part) => part.Type === 2)
      .map((part) => part.Text)
      .join("\n\n")
      .trim();
  } catch (err) {
    if (!closed) console.error("Could not load the message for this status", err);
  }
});

function toggle(event: MouseEvent) {
  popover.value?.toggle(event);
}
</script>

<style scoped>
.wait-details {
  width: min(22rem, 78vw);
  max-height: 65dvh;
  overflow: auto;
  color: var(--text-primary);
  font-size: var(--font-size-13);
  line-height: 1.5;
  overflow-wrap: anywhere;
}
.source-message {
  display: flex;
  flex-direction: column-reverse;
  max-height: min(15rem, 30dvh);
  overflow: auto;
  overscroll-behavior: contain;
}
.source-message > * {
  flex: none;
  min-width: 0;
}
.heading {
  margin-top: 0.625rem;
  font-size: var(--font-size-12);
  font-weight: 600;
  color: var(--text-secondary);
}
p, ul {
  margin: 0.25rem 0 0;
}
ul {
  padding-inline-start: 1rem;
}
</style>
