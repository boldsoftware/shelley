<template>
  <div v-if="rows.length && !dismissed" class="source-notice">
    <div class="resource-notice hook-health-notice">
      <span class="resource-notice-icon" aria-hidden="true">i</span>
      <strong class="resource-notice-text">{{ rows.length === 1 ? t("skillSourceSingle") : t("skillSourcesCount").replace("{count}", String(rows.length)) }}</strong>
      <button type="button" class="resource-notice-link" :aria-label="t('skillSourcesDetails')" aria-haspopup="dialog" @click="panel?.toggle($event)">{{ t("noticeDetails") }}</button>
      <button type="button" class="btn-icon resource-notice-dismiss" :aria-label="t('skillSourcesDismiss')" @click="dismiss">×</button>
    </div>

    <Popover ref="panel" :aria-label="t('skillSourcesTitle')">
      <div class="source-panel notice-popout">
        <header><strong>{{ t("skillSourcesTitle") }}</strong><button type="button" class="btn-icon" :aria-label="t('skillSourcesClose')" @click="panel?.hide()">×</button></header>
        <div class="source-list">
          <section v-for="s in rows" :key="s.name">
            <strong><code>{{ s.name }}</code></strong>
            <div class="source-path"><small>{{ t(s.unavailable ? "skillSourceUnavailable" : "skillSourceInUse") }}</small><code>{{ s.source_path || t("skillSourceUnknown") }}</code></div>
            <div v-for="p in s.shadowed_sources" :key="p" class="source-path"><small>{{ t("skillSourceAlsoFound") }}</small><code>{{ p }}</code></div>
          </section>
        </div>
        <footer><button type="button" class="resource-notice-link" :disabled="busy" @click="review">{{ t("skillSourcesReview") }}</button>
          <span>{{ t("skillSourcesReviewHint") }}</span>
          <span v-if="failure" role="alert">{{ failure }}</span>
        </footer>
      </div>
    </Popover>
  </div>
</template>

<script setup lang="ts">
import { ref, watch } from "vue";
import Popover from "primevue/popover";
import { navigateToConversationSlug } from "../composables/subagentLive";
import { api, apiFetch, type SkillDescriptor } from "../../services/api";
import { useI18n } from "../composables/i18n";
const { t } = useI18n();
const props = defineProps<{ cwd?: string | null; conversationId?: string | null }>();
const rows = ref<SkillDescriptor[]>([]);
const dismissed = ref(false);
const panel = ref<InstanceType<typeof Popover>>();

const busy = ref(false), failure = ref("");
async function review() {

  busy.value = true;
  failure.value = "";
  try {
    const draft = await api.createDraft({cwd: props.cwd || undefined, draft: "Review these skill sources. Which overrides look intentional? Suggest changes only where useful; ask before editing.\n\n" + rows.value.map(s => `${s.name}: ${s.unavailable ? "unavailable" : "in use"}: ${s.source_path || "unknown"}; also found: ${(s.shadowed_sources || []).join(", ")}`).join("\n")});
    panel.value?.hide();
    navigateToConversationSlug(encodeURIComponent(draft.conversation_id));
  } catch (e) { failure.value = String(e); }
  finally { busy.value = false; }
}
let key = "";
function dismiss() {
  localStorage.setItem(key, "1");
  dismissed.value = true;
}
watch(() => [props.cwd, props.conversationId], async ([cwd, id], _, cleanup) => {
  rows.value = [];

  if (!cwd && !id) return;
  const controller = new AbortController();
  cleanup(() => controller.abort());
  const params = new URLSearchParams({ cwd: cwd || "" });
  if (id) params.set("conversation_id", id);
  try {
    const resp = await apiFetch(`/api/skills?${params}`, "Failed to load skill sources", {signal: controller.signal});
    const catalog: { skills: SkillDescriptor[] } = await resp.json();
    if (controller.signal.aborted) return;
    const conflicts = catalog.skills.filter(s => s.unavailable || s.shadowed_sources?.length).sort((a,b) =>
      a.name.localeCompare(b.name));
    key = "skill-source-notice:" + JSON.stringify(conflicts.map(s => [s.name, s.source_path, s.shadowed_sources, s.unavailable]));
    dismissed.value = localStorage.getItem(key) === "1";
    rows.value = conflicts;
  } catch (error) {
    if (!controller.signal.aborted) console.warn("Could not check skill sources", error);
  }
}, { immediate: true });
</script>

<style scoped>

.source-list {max-height:42vh;overflow:auto}
.source-list section {padding:.8rem 0;border-top:1px solid var(--border-color,#8884)}
.source-path {display:grid;grid-template-columns:4.5rem 1fr;align-items:baseline;gap:.4rem;margin-top:.35rem}
.source-path small,.source-panel footer span {opacity:.7}
.source-path code {font-size:.78rem;overflow-wrap:anywhere}

</style>
