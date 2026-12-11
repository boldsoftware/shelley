<template>
  <Modal :is-open="isOpen" title="Executable tools" class-name="modal-xwide" @close="emit('close')">
    <template #title-right><div class="models-header-actions">
      <Button size="small" label="+ Add executable" :disabled="loading || loadFailed || busy" @click="picking = true" />
    </div></template>
    <div class="models-modal" :class="{ 'models-modal-list': tools.length }">
    <div v-if="!loading && !tools.length && !loadFailed" class="models-empty">
      <p>No executable tools.</p>
      <p class="models-empty-hint">Add a trusted host program, then grant it to a profile.</p>
    </div>
    <hr v-if="tools.length" class="exec-rule" />
    <ul v-if="tools.length" class="exec-registry" aria-label="Executable tools">
      <li v-for="row in tools" :key="row.id" class="exec-registry-row">
        <button type="button" class="exec-tool-name models-cell-name" @click="openDetails(row)">{{ row.saved!.name }}</button>
        <div class="models-cell-actions">
          <template v-if="deleting === row.id"><Button size="small" severity="danger" label="Delete" @click="remove(row)" /><Button size="small" text label="Cancel" @click="deleting = null" /></template>
          <template v-else>
            <Button size="small" text class="exec-details" aria-label="Details" @click="openDetails(row)"><span class="exec-details-label">Details</span><i class="pi pi-chevron-right exec-details-arrow" aria-hidden="true" /></Button>
            <Button class="btn-icon btn-danger exec-desktop-delete" text severity="danger" :aria-label="`Delete ${row.saved!.name}`" @click="deleting = row.id"><i class="pi pi-trash" /></Button>
          </template>
        </div>
        <div class="exec-row-meta">
          <span class="exec-row-hint">{{ unavailable[row.saved!.name] || row.hint }}</span>
          <div v-if="usage[row.saved!.name]?.length" class="exec-profile-column">
            <ExecutableProfileBadges :names="usage[row.saved!.name]" @open-profile="emit('open-profiles', $event)" />
          </div>
        </div>
      </li>
    </ul>
    <p v-if="error" class="profiles-error" role="alert">{{ error }}</p>
    </div>
  </Modal>
  <Modal :is-open="!!detail" :title="detail?.isNew ? 'Add executable' : detail?.saved?.name || 'Executable'" class-name="modal-wide executable-review" @close="closeDetail">
    <template #title-right><Button v-if="detail?.saved && !unavailable[detail.saved.name]" size="small" severity="secondary" label="Refresh" :loading="detail.discovering" :disabled="busy || detail.discovering" @click="refresh(detail)" /></template>
    <div v-if="detail" class="review-content">
      <code class="registry-path">{{ detail.path }}</code>
      <div v-if="detail.saved?.hint">
        <small>Hint</small>
        <div class="detail-hint">{{ detail.saved.hint }}</div>
      </div>
      <p v-if="detail.saved && unavailable[detail.saved.name]" role="status">{{ unavailable[detail.saved.name] }}</p>
      <p v-if="detail.discovering" role="status">Reading help…</p>
      <p v-if="detail.helpError || error" class="models-error" role="alert">{{ detail.helpError || error }}</p>
      <p v-if="detail.refreshed && !detail.receipt">Up to date.</p>
      <template v-if="detail.descriptor">
        <template v-if="detail.receipt && detail.saved && detail.saved.help !== detail.descriptor.help">
          <small>Saved Help Text</small><pre class="help-text">{{ detail.saved.help }}</pre>
        </template>
        <small>{{ detail.saved ? (detail.receipt ? 'Proposed Help Text' : 'Saved Help Text') : 'Help Text' }}</small><pre class="help-text">{{ detail.descriptor.help }}</pre>
      </template>
      <section v-if="detail.saved" class="review-profiles">
        <h3 class="advanced-settings-header">Profiles</h3>
        <p class="profiles-hint">Changes to tool access save immediately.</p>
        <div v-for="profile in profiles" :key="profile.name" class="tool-override-row">
          <span class="tool-override-name wrap-cell">{{ profile.name }}</span>
          <div class="tool-override-choices" role="group" :aria-label="profile.name">
            <button
              v-for="on in [true, false]"
              :key="String(on)"
              type="button"
              class="tool-override-choice"
              :class="{ active: hasGrant(profile, detail.saved.name) === on }"
              :aria-pressed="hasGrant(profile, detail.saved.name) === on"
              :disabled="busy || (on && !!unavailable[detail.saved.name])"
              @click="setGrant(profile.name, detail.saved.name, on)"
            >{{ on ? 'On' : 'Off' }}</button>
          </div>
        </div>
      </section>

      <div v-if="detail.isNew && detail.descriptor">
        <label for="executable-hint">Hint (optional)</label>
        <InputText id="executable-hint" v-model="detail.hint" class="review-hint" placeholder="When should Shelley use this tool?" :disabled="detail.discovering" @input="detail.receipt = ''" />
      </div>
    </div>
    <template #footer>
      <div class="review-actions">
        <Button v-if="detail?.saved && !detail.receipt" class="exec-mobile-delete" text severity="danger" :label="deleting === detail.id ? 'Confirm delete' : 'Delete tool'" :disabled="busy || detail.discovering" @click="deleting === detail.id ? remove(detail) : deleting = detail.id" />
        <Button text severity="secondary" :label="detail?.isNew || detail?.receipt ? 'Cancel' : 'Close'" @click="closeDetail" />
        <Button v-if="detail?.isNew && !detail.receipt && !detail.discovering" :label="detail.helpError ? 'Retry' : 'Update preview'" @click="readHelp(detail)" />
        <Button v-if="detail?.receipt && !detail.discovering" :label="detail?.isNew ? 'Add tool' : 'Save'" :loading="busy" @click="persist()" />
      </div>
    </template>
  </Modal>
  <DirectoryPickerModal v-if="picking" :is-open="true" executables-only
    :initial-path="lastDirectory" @select="pickPath" @close="picking = false" />
</template>
<script setup lang="ts">
import { computed, ref, watch } from "vue";

import Button from "primevue/button";
import InputText from "primevue/inputtext";
import Modal from "./Modal.vue";
import DirectoryPickerModal from "./DirectoryPickerModal.vue";
import ExecutableProfileBadges from "./ExecutableProfileBadges.vue";
import { ApiError, executableToolsApi, profilesApi } from "../../services/api";
import type { ExecutableTool, Profile } from "../../types";


const props = defineProps<{ isOpen: boolean }>();
const emit = defineEmits<{ close: []; "open-profiles": [name: string] }>();
type Descriptor = ExecutableTool;
type Draft = {
  id: number;
  path: string;
  hint: string;
  descriptor: Descriptor | null;
  saved?: Descriptor;
  receipt: string;
  isNew: boolean;
  discovering: boolean;
  helpError: string;
  refreshed?: boolean;
};
const tools = ref<Draft[]>([]);

const unavailable = ref<Record<string, string>>(Object.create(null));
const profiles = ref<Profile[]>([]);
const usage = computed(() => {
  const byTool: Record<string, string[]> = Object.create(null);
  for (const profile of profiles.value) {
    for (const name of profile.enabled_executable_tools ?? []) (byTool[name] ??= []).push(profile.name);
  }
  return byTool;
});
const revision = ref("");
const picking = ref(false);
const lastDirectory = ref<string>();
function pickPath(path: string) {
  picking.value = false;
  lastDirectory.value = path.slice(0, path.lastIndexOf("/")) || "/";
  const current = tools.value.find(row => row.path === path);
  if (current) { detail.value = { ...current }; return; }
  detail.value = { id: nextId++, path, hint: "", descriptor: null, receipt: "", isNew: true, discovering: false, helpError: "" };
  void readHelp(detail.value);
}
const detail = ref<Draft | null>(null);
const deleting = ref<number | null>(null);
function openDetails(row: Draft) { deleting.value = null; detail.value = { ...row }; }
function closeDetail() { if (!busy.value) { detail.value = null; deleting.value = null; error.value = ""; } }
function remove(row: Draft) { void persist(row); }
const error = ref("");
const busy = ref(false);
const loading = ref(false);
const loadFailed = ref(false);
let nextId = 0;
watch(() => props.isOpen, async (open) => {
  if (!open) return;
  await load();
});
async function load() {
  error.value = "";
  loading.value = true;
  loadFailed.value = false;
  try {
    const [snapshot, profileList] = await Promise.all([executableToolsApi.list(), profilesApi.list()]);
    profiles.value = profileList;

    unavailable.value = Object.assign(Object.create(null), snapshot.unavailable);
    revision.value = snapshot.revision;
    tools.value = snapshot.tools.map((tool) => ({
      id: nextId++, path: tool.path, hint: tool.hint || "", descriptor: tool, saved: tool, receipt: "", isNew: false,
      discovering: false, helpError: "",
    }));
    const path = tools.value[0]?.path;
    if (!lastDirectory.value && path) lastDirectory.value = path.slice(0, path.lastIndexOf("/")) || "/";
  } catch (err) {
    error.value = String(err);
    loadFailed.value = true;
  } finally {
    loading.value = false;
  }
}

function hasGrant(profile: Profile, tool: string) {
  return profile.enabled_executable_tools?.includes(tool) ?? false;
}

async function setGrant(name: string, tool: string, on: boolean) {
  const profile = profiles.value.find((p) => p.name === name);
  if (busy.value || !profile || hasGrant(profile, tool) === on) return;
  error.value = "";
  busy.value = true;
  try {
    profile.enabled_executable_tools = await profilesApi.setExecutableTool(name, tool, on, revision.value);
  } catch (err) {
    error.value = err instanceof ApiError && err.status === 409
      ? "Profiles or tools changed. Reopen Executable tools and try again."
      : String(err);
  } finally {
    busy.value = false;
  }
}

function invalidate(tool: Draft) {
  tool.receipt = "";
  tool.descriptor = null;
  tool.helpError = "";
}
async function refresh(tool: Draft) {
  if (!tool.saved || tool.discovering) return;
  tool.discovering = true;
  tool.refreshed = false;
  tool.receipt = "";
  tool.descriptor = tool.saved;
  tool.helpError = "";
  try {
    const result = await executableToolsApi.refresh(tool.saved.name);
    tool.descriptor = result;
    tool.receipt = result.help !== tool.saved.help || result.hint !== tool.saved.hint ? result.receipt : "";
    tool.refreshed = true;
  } catch (err) {
    tool.helpError = String(err);
  } finally {
    tool.discovering = false;
  }
}
async function readHelp(tool: Draft) {
  if (tool.discovering) return;
  invalidate(tool);
  tool.discovering = true;
  try {
    const result = await executableToolsApi.help(tool.path, tool.hint);
    tool.descriptor = result;
    tool.receipt = result.receipt;
  } catch (err) {
    tool.helpError = err instanceof Error ? err.message : String(err);
  } finally {
    tool.discovering = false;
  }
}
async function persist(removed?: Draft) {
  error.value = "";
  busy.value = true;
  try {
    const changed = detail.value?.receipt ? detail.value : null;
    await executableToolsApi.save({base_revision: revision.value, keep: tools.value.filter(t => t.id !== removed?.id && t.id !== changed?.id).map(t => t.saved!.name), receipts: changed ? [changed.receipt] : []});
    detail.value = null; deleting.value = null;
    await load();
  } catch (err) {
    if (err instanceof ApiError && err.status === 409) {
      deleting.value = null; detail.value = null;
      await load();
      if (!loadFailed.value) error.value = "The tool list changed. Nothing was saved. Review the updated list and try again.";
    } else error.value = String(err);
  } finally { busy.value = false; }
}
</script>
<style scoped>
.wrap-cell { white-space:normal; overflow-wrap:anywhere; }
.detail-hint { white-space:pre-wrap; overflow-wrap:anywhere; }
.exec-rule { width:100%; margin:.25rem 0 0; border:0; border-top:1px solid var(--border); }
.exec-registry { list-style:none; margin:0; padding:0; min-height:0; overflow:auto; }
.exec-registry-row { display:grid; grid-template-columns:minmax(0,1fr) auto; align-items:center; gap:.15rem .7rem; padding:.5rem 1rem; }
.exec-registry-row + .exec-registry-row { border-top:1px solid var(--border); }
.exec-tool-name { min-width:0; overflow:hidden; text-overflow:ellipsis; text-align:start; color:inherit; background:none; border:0; padding:0; font-size:inherit; cursor:pointer; }
.exec-tool-name:hover { text-decoration:underline; }
.exec-row-meta { grid-column:1 / -1; display:grid; grid-template-columns:minmax(0,1fr) clamp(9rem,30%,16rem); align-items:start; gap:.65rem; }
.exec-row-hint { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-size:var(--font-size-13); color:var(--text-secondary); }
.exec-profile-column { grid-column:2; padding-inline-start:.65rem; border-inline-start:1px solid var(--border); }
.exec-row-meta:not(:has(.exec-profile-column)) .exec-row-hint:empty { display:none; }
.exec-details-arrow { display:none; }

.review-content { display:grid; gap:.75rem; }
.review-profiles > h3 { margin:0 0 .4rem; }
.review-profiles > .profiles-hint { margin:0 0 .35rem; }
.review-profiles > .tool-override-row { padding:.3rem 0; }
.review-profiles .tool-override-name { font-family:inherit; font-size:var(--font-size-13, .8125rem); font-weight:500; }
.registry-path { overflow-wrap:anywhere; color:var(--text-secondary); }
.review-hint { width:100%; }
.review-actions { display:flex; justify-content:flex-end; gap:.5rem; width:100%; }
.help-text { padding:.7rem; background:var(--bg-tertiary); overflow:auto; white-space:pre-wrap; overflow-wrap:anywhere; max-height:17rem; border-radius:.4rem; }
.exec-mobile-delete { display:none; }
@media (max-width: 640px) {
  .exec-mobile-delete { display:inline-flex; margin-inline-end:auto; }
  .exec-desktop-delete, .exec-details-label { display:none; }
  .exec-details-arrow { display:inline; }
  .exec-row-meta { grid-template-columns:minmax(0,1fr); gap:.25rem; }
  .exec-row-hint:empty { display:none; }
  .exec-profile-column { grid-column:1; padding:0; border:0; }
}
</style>
