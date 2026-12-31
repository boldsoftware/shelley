<template>
  <div class="graph-checks">
    <span>{{ label }}{{ repeated ? " · latest first" : "" }}</span>
    <button v-for="[key, check] in links" :key="key" type="button" class="graph-check"
      :class="{ failed: !check.passed && !check.note, uncertain: check.note }"
      :aria-label="description(check)" :title="description(check)" @click="emit('jump', check)">
      <i class="pi" :class="check.note ? 'pi-question-circle' : check.passed ? 'pi-check-circle' : 'pi-times-circle'" aria-hidden="true" />
      {{ check.name }}<span v-if="check.note">· {{ check.note }}</span>
      <i class="pi pi-arrow-up-right" aria-hidden="true" />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from "vue";
import type { GraphCheck } from "./chatGraphLanes";

const props = defineProps<{ label: string; checks: GraphCheck[] }>();
const links = computed(() => new Map(props.checks.map(c => [`${c.id}:${c.toolUseId}:${c.name}:${c.note ?? c.passed}`, c])));
const repeated = computed(() => new Set([...links.value.values()].map(c => c.name)).size < links.value.size);
const emit = defineEmits<{ jump: [check: GraphCheck] }>();
function description(check: GraphCheck) {
  return `${check.name} ${check.note ?? (check.passed ? "passed" : "failed")} · Show output in chat`;
}
</script>

<style scoped>
.graph-checks {
  grid-column:1/-1; display:flex; flex-wrap:wrap; align-items:center; gap:5px 6px;
  margin-top:5px; font-size:12px; color:var(--mute);
}
.graph-checks .graph-check {
  display:inline-flex; align-items:center; gap:5px; padding:4px 7px; border-radius:7px;
  font-weight:550; line-height:16px; color:var(--green);
  border:1px solid color-mix(in srgb,currentColor 20%,transparent);
  background:color-mix(in srgb,currentColor 7%,transparent);
}
.graph-check.uncertain { color:var(--mute); background:none; border-color:var(--rule); }
.graph-check.failed { color:var(--red); }
.graph-check .pi { font-size:12px; }
.graph-check .pi-arrow-up-right { font-size:9px; opacity:.75; }
.graph-check:is(:hover,:focus-visible) { background:color-mix(in srgb,currentColor 14%,transparent); }
</style>
