<!-- show_web_page tool: one row linking the page shown to the user, with
     localhost links mapped to this machine's public URL. -->
<template>
  <ToolCard
    emoji="🌐"
    :complete="complete"
    :is-running="isRunning"
    :tool-invoked-at="toolInvokedAt"
  >
    <template #summary>
      <span class="tool-command">
        {{ hasError ? "Couldn't show" : complete ? "Showed" : "Showing" }}
        <a
          class="show-web-page-link"
          :href="href"
          target="_blank"
          rel="noopener noreferrer"
          @click.stop
          >{{ label }}</a
        >
      </span>
    </template>
    <ToolSection
      v-if="complete"
      label="Result"
      :text="result || '(no output)'"
      :has-error="hasError"
      :execution-time="executionTime"
    />
  </ToolCard>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { localhostLinkOptionsFromInit, rewriteLocalhostLink } from "../../../utils/linkify";
import ToolCard from "./ToolCard.vue";
import ToolSection from "./ToolSection.vue";
import { inputString, resultText, toolComplete, type ToolProps } from "./toolProps";

const props = defineProps<ToolProps>();

const href = computed(() =>
  rewriteLocalhostLink(inputString(props.toolInput, "url"), localhostLinkOptionsFromInit()),
);
const label = computed(() => href.value.replace(/^https?:\/\//i, "") || "...");
const result = computed(() => resultText(props.toolResult));
const complete = computed(() => toolComplete(props));
</script>
