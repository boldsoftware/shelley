<!-- A conversation's activity mark (activityMark): the dot, a turn's spinner,
     or the hourglass of an agent between turns with work of its own. -->
<template>
  <span
    v-if="mark === 'hourglass'"
    v-bind="$attrs"
    class="activity-hourglass"
    role="img"
    :title="t('agentAwaitingWork')"
    :aria-label="t('agentAwaitingWork')"
  >
    <svg viewBox="0 0 12 14" fill="none" stroke="currentColor" aria-hidden="true">
      <path
        stroke-linecap="round"
        stroke-linejoin="round"
        stroke-width="1.4"
        d="M2 1h8M2 13h8M3 1v2.5L6 7l3-3.5V1M3 13v-2.5L6 7l3 3.5V13"
      />
    </svg>
  </span>
  <span
    v-else-if="mark === 'input'"
    v-bind="$attrs"
    class="activity-input"
    role="img"
    :title="inputAction || 'Needs your input'"
    :aria-label="inputAction || 'Needs your input'"
  />
  <span v-else-if="mark === 'spinner'" v-bind="$attrs" class="activity-spinner" />
  <span v-else-if="mark === 'dot'" v-bind="$attrs" class="working-indicator" />
</template>

<script setup lang="ts">
import { useI18n } from "../composables/i18n";
import type { ActivityMark } from "../../utils/workingConversations";

defineOptions({ inheritAttrs: false });
defineProps<{ mark: ActivityMark | null; inputAction?: string }>();
const { t } = useI18n();
</script>

<style scoped>
.activity-input {
  display: inline-block;
  flex: none;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: white;
  box-shadow: 0 0 0 1px rgb(0 0 0 / 45%);
}
</style>
