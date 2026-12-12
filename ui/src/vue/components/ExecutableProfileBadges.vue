<template>
  <div ref="group" class="executable-profile-badges">
    <button v-if="names.length === 1 || (names.length > 1 && !expanded && firstFits)" type="button" class="badge" @click="emit('open-profile', names[0])">{{ names[0] }}</button>
    <button v-if="names.length > 1" type="button" :class="expanded ? 'collapse' : 'badge'" :aria-expanded="expanded" @click="expanded = !expanded">
      {{ expanded ? 'Hide profiles' : firstFits ? `+${names.length - 1} more` : `${names.length} profiles` }}
    </button>
    <div v-if="expanded && names.length > 1" class="expanded-badges">
      <button v-for="name in names" :key="name" type="button" class="badge" @click="emit('open-profile', name)">{{ name }}</button>
    </div>
    <span v-if="names.length > 1" class="probe-clip" aria-hidden="true"><span ref="probe" class="badge-probe"><span class="badge">{{ names[0] }}</span><span class="badge">+{{ names.length - 1 }} more</span></span></span>
  </div>
</template>

<script setup lang="ts">
import { ref, watchEffect } from "vue";

defineProps<{ names: string[] }>();
const emit = defineEmits<{ "open-profile": [name: string] }>();
const group = ref<HTMLElement>();
const probe = ref<HTMLElement>();
const expanded = ref(false);
const firstFits = ref(false);

watchEffect((onCleanup) => {
  const container = group.value;
  const sample = probe.value;
  if (!container || !sample) return;
  const update = () => { firstFits.value = sample.getBoundingClientRect().width <= container.clientWidth; };
  const observer = new ResizeObserver(update);
  observer.observe(container);
  observer.observe(sample);
  update();
  onCleanup(() => observer.disconnect());
}, { flush: "post" });
</script>

<style scoped>
.executable-profile-badges { position:relative; display:flex; align-items:center; gap:.5rem; min-width:0; }
.badge, .collapse { cursor:pointer; font:inherit; font-size:var(--font-size-12); background:transparent; }
.badge { box-sizing:border-box; height:1.375rem; line-height:1.25rem; flex:none; padding:0 .45rem; border:1px solid var(--accent, #6366f1); border-radius:999px; color:var(--accent, #6366f1); max-width:100%; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
.badge:hover, .collapse:hover { text-decoration:underline; }
.collapse { color:var(--text-secondary); border:0; padding:0; text-align:start; text-decoration:underline; text-underline-offset:.15em; }
.executable-profile-badges:has(.expanded-badges) { flex-direction:column; align-items:flex-start; }
.expanded-badges { display:flex; flex-wrap:wrap; gap:.25rem; max-width:100%; }
.probe-clip { position:absolute; inset:0; overflow:hidden; visibility:hidden; pointer-events:none; }
.badge-probe { display:flex; gap:.5rem; width:max-content; }
</style>
