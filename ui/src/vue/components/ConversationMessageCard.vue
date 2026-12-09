<!-- A message delivered from another conversation (a subagent's message_parent,
     or a parent's message to its subagent) or sent by a program (a timer, a
     watcher, a script), rendered as a tool card: the sender's slug or name, a
     tag ("from parent", "from parent via NAME" when a program sent it on the
     parent's behalf, or "message" from a subagent; a program's name just
     ends in a colon, behind ✉️ rather than the subagent ⚡), and the first line. A message that fits on one short line shows in full in
     the header; longer ones expand into the verbatim text, shown like other
     tool cards' details, with URLs linked. -->
<template>
  <div class="tool" data-testid="conversation-message-card">
    <div
      :class="['tool-header', { 'tool-header--static': !expandable }]"
      @click="expandable && (isExpanded = !isExpanded)"
    >
      <div class="tool-summary conversation-message-card-summary">
        <span class="tool-emoji">{{ "name" in source ? "✉️" : "⚡" }}</span>
        <div class="conversation-message-card-line">
          <span class="tool-command conversation-message-card-slug" @click.stop>
            <ConversationSourceLink v-if="link" :source="link" />
            <template v-else>{{ name }}</template>
            <template v-if="name">:</template>
          </span>
          <span v-if="tag" class="tool-tag">{{ tag }}</span>
          <span
            :class="[
              'tool-command',
              'conversation-message-card-headline',
              { 'conversation-message-card-full': !expandable },
            ]"
            data-testid="conversation-message-card-headline"
            >{{ firstLine }}</span
          >
        </div>
      </div>
      <button
        v-if="expandable"
        class="tool-toggle"
        :aria-label="isExpanded ? 'Collapse' : 'Expand'"
        :aria-expanded="isExpanded"
      >
        <ToolChevron :expanded="isExpanded" />
      </button>
    </div>
    <div v-if="isExpanded" class="tool-details">
      <div class="tool-section">
        <div class="tool-label">Message:</div>
        <div class="tool-code">
          <template v-for="(part, i) in bodyParts" :key="i">
            <a
              v-if="part.type === 'link'"
              :href="part.href"
              target="_blank"
              rel="noopener noreferrer"
              class="text-link"
              >{{ part.content }}</a
            >
            <template v-else>{{ part.content }}</template>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import { localhostLinkOptionsFromInit, parseLinks } from "../../utils/linkify";
import {
  automatedHeadline,
  type AutomatedMessageSource,
  type ConversationMessageSource,
} from "../../utils/messageSource";
import ConversationSourceLink from "./ConversationSourceLink.vue";
import ToolChevron from "./tools/ToolChevron.vue";

const props = defineProps<{
  source: ConversationMessageSource | AutomatedMessageSource;
  text: string;
}>();

/** Longest single-line message shown in full in the header. */
const HEADLINE_MAX = 80;

// A program's name is plain text, unless a conversation's tools ran it: then
// the name is that conversation's slug and links to it.
const name = computed(() => ("name" in props.source ? props.source.name : ""));
const link = computed(() => {
  const source = props.source;
  if ("relationship" in source) return source;
  return source.conversationId
    ? { conversationId: source.conversationId, slug: source.name }
    : null;
});
const tag = computed(() => {
  const source = props.source;
  if ("name" in source) return "";
  if (source.relationship === "subagent") return "message";
  return source.via ? `from parent via ${source.via}` : "from parent";
});
const isExpanded = ref(false);
const trimmed = computed(() =>
  "name" in props.source ? automatedHeadline(props.source.name, props.text.trim()) : props.text.trim(),
);
const firstLine = computed(() => trimmed.value.split(/\r?\n/)[0]);
const bodyParts = computed(() => parseLinks(props.text, localhostLinkOptionsFromInit()));
const expandable = computed(
  () => firstLine.value !== trimmed.value || trimmed.value.length > HEADLINE_MAX,
);
</script>

<style scoped>
/* The emoji sits on the first line when the message wraps below. */
.conversation-message-card-summary {
  align-items: baseline;
}
/* Sender, tag and message flow like a sentence: where the message would get
   less than its basis beside the sender, and always on phones, it takes its
   own line, under the sender rather than squeezed into a column next to it. */
.conversation-message-card-line {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0.25rem 0.5rem;
  flex: 1;
  min-width: 0;
}
.conversation-message-card-slug {
  flex-shrink: 0;
  max-width: 40%;
}
.conversation-message-card-slug:has(.sender-profile) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: .3rem;
  max-width: 100%;
}
.conversation-message-card-line:has(.sender-profile) > .tool-tag { display: none; }
.conversation-message-card-headline {
  flex: 1 1 17rem;
  min-width: 0;
}
@media (max-width: 700px) {
  .conversation-message-card-headline {
    flex-basis: 100%;
  }
}
/* Styled like the subagent card's slug; the link shows only on hover. */
.conversation-message-card-slug :deep(a) {
  color: inherit;
  text-decoration: none;
}
.conversation-message-card-slug a:hover {
  text-decoration: underline;
}
/* Nothing to expand: wrap rather than hide the end of the message. */
.conversation-message-card-full {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
