<!-- Vue port of components/WebSearchTool.tsx (incl. inlined WebSearchResultItem).
     Preserves: .tool, .tool-header, .tool-summary, .tool-emoji 🔍, .tool-command,
     .web-search-query, .tool-success, .tool-error, .tool-toggle, .web-search-results,
     .web-search-result, .web-search-result-title, .web-search-result-meta,
     .web-search-result-url, .web-search-result-age,
     data-testid tool-call-running/completed. -->
<template>
  <div class="tool" :data-testid="isComplete ? 'tool-call-completed' : 'tool-call-running'">
    <div
      class="tool-header"
      :class="{ 'tool-header--static': !hasDetails }"
      @click="toggleExpanded"
    >
      <div class="tool-summary">
        <span class="tool-emoji" :class="{ running: isRunning }">🔍</span>
        <span class="tool-command">
          {{ title }}<span v-if="preview">: </span
          ><span v-if="preview" class="web-search-query-preview">{{ preview }}</span>
        </span>
        <span v-if="isComplete && hasError" class="tool-error">Error</span>
        <span v-else-if="isComplete && hasResults" class="tool-success">
          {{ resultCount }} result{{ resultCount !== 1 ? "s" : "" }}
        </span>
      </div>
      <button
        v-if="hasDetails"
        class="tool-toggle"
        :aria-label="isExpanded ? 'Collapse' : 'Expand'"
        :aria-expanded="isExpanded"
      >
        <ToolChevron :expanded="isExpanded" />
      </button>
    </div>
    <GoogleSearchSuggestions v-for="(html, index) in suggestions" :key="index" :html="html" />
    <div v-if="isExpanded" class="web-search-details">
      <RunningToolTime v-if="isRunning" :start-time="toolInvokedAt" />
      <div v-if="pageURL" class="web-search-queries">
        <div class="tool-label">URL</div>
        <pre v-if="pageHref" class="tool-code"><a class="underline" :href="pageHref" target="_blank" rel="noopener noreferrer">{{ pageURL }}</a></pre>
        <pre v-else class="tool-code">{{ pageURL }}</pre>
      </div>
      <div v-if="hasQueries" class="web-search-queries">
        <div class="tool-label">{{ queries.length === 1 ? "Query" : "Queries" }}</div>
        <pre v-for="searchQuery in queries" :key="searchQuery" class="tool-code">{{
          searchQuery
        }}</pre>
      </div>
      <div v-if="hasError && errorMessage" class="web-search-queries">
        <div class="tool-label">Error</div>
        <pre class="tool-code error">{{ errorMessage }}</pre>
      </div>
      <div v-if="hasResults" class="web-search-results">
        <div v-for="(result, index) in results" :key="index" class="web-search-result">
          <a
            v-if="safeHttpHref(result.URL)"
            :href="safeHttpHref(result.URL)"
            target="_blank"
            rel="noopener noreferrer"
            class="web-search-result-title"
          >
            {{ result.Title || "Untitled" }}
          </a>
          <span v-else class="web-search-result-title">{{ result.Title || "Untitled" }}</span>
          <div class="web-search-result-meta">
            <span class="web-search-result-url">{{ result.URL || "" }}</span>
            <span v-if="result.PageAge" class="web-search-result-age">{{ result.PageAge }}</span>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import type { LLMContent } from "../../../types";
import GoogleSearchSuggestions from "../GoogleSearchSuggestions.vue";
import ToolChevron from "./ToolChevron.vue";
import RunningToolTime from "./RunningToolTime.vue";

const props = defineProps<{
  toolInput?: unknown;
  isRunning?: boolean;
  toolInvokedAt?: string | null;
  searchResults?: LLMContent[];
  toolResult?: LLMContent[];
  display?: unknown;
  hasError?: boolean;
  executionTime?: string;
}>();

const isExpanded = ref(false);
const input = computed(() =>
  props.toolInput && typeof props.toolInput === "object"
    ? (props.toolInput as { action?: string; url?: string; query?: string; queries?: string[] })
    : undefined,
);
const isPageOpen = computed(() => input.value?.action === "open_page");
const pageURL = computed(() => {
  const url = input.value?.url;
  return isPageOpen.value && typeof url === "string" ? url.trim() : "";
});
function safeHttpHref(raw: string | undefined): string {
  if (!raw) return "";
  const trimmed = raw.trim();
  const url = URL.canParse(trimmed) ? new URL(trimmed) : null;
  return url?.protocol === "https:" || url?.protocol === "http:" ? url.href : "";
}

const pageHref = computed(() => safeHttpHref(pageURL.value));

// Anthropic sends {"query": "..."}; OpenAI Responses sends {"queries": [...]};
// the client-side web_search tool accepts either or both.
const queries = computed(() => {
  const { query, queries } = input.value || {};
  const values = [query, ...(Array.isArray(queries) ? queries : [])]
    .filter((value) => typeof value === "string")
    .map((value) => value.trim())
    .filter((value) => value !== "");
  return [...new Set(values)];
});

const blocks = computed(() => props.searchResults || props.toolResult || []);
const displayResults = computed(() => {
  if (!props.display || typeof props.display !== "object") return null;
  const raw = (props.display as { results?: unknown }).results;
  if (!Array.isArray(raw)) return null;
  return raw
    .filter((item): item is Record<string, unknown> => !!item && typeof item === "object")
    .map((item) => ({
      Title: typeof item.title === "string" ? item.title : "",
      URL: typeof item.url === "string" ? item.url : "",
      PageAge: typeof item.published_date === "string" ? item.published_date : "",
    }));
});
const results = computed(() => {
  if (displayResults.value !== null) return displayResults.value;
  return blocks.value.filter(
    (block) => !block.GoogleSearchSuggestions && (!!block.URL || !!block.Title),
  );
});
const errorMessage = computed(() => {
  if (!props.hasError) return "";
  return (props.toolResult || [])
    .map((block) => block.Text || "")
    .filter((text) => text.trim() !== "")
    .join("\n");
});
const suggestions = computed(() =>
  blocks.value.flatMap((block) =>
    block.GoogleSearchSuggestions ? [block.GoogleSearchSuggestions] : [],
  ),
);
// OpenAI's server-side search doesn't deliver structured results to us;
// the citations are attached to the assistant's message text instead.
// So "complete with 0 results" is normal for OpenAI — only mark running
// based on the isRunning flag.
const isComplete = computed(() => !props.isRunning);
const resultCount = computed(() => results.value.length);
const hasQueries = computed(() => queries.value.length > 0);
const hasResults = computed(() => resultCount.value > 0);
const title = computed(() => {
  if (isPageOpen.value) return "Opened Page";
  if (hasQueries.value || hasResults.value || suggestions.value.length > 0 || props.hasError) {
    return "Web Search";
  }
  return isComplete.value ? "Web Lookup · details unavailable" : "Web Lookup";
});
const preview = computed(() => pageURL.value || queries.value.join(" / "));
const hasDetails = computed(
  () => !!props.isRunning || !!preview.value || hasResults.value || !!errorMessage.value,
);

function toggleExpanded() {
  if (hasDetails.value) isExpanded.value = !isExpanded.value;
}
</script>
