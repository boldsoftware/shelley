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
    <ul v-if="tools.length && !loading && !loadFailed" class="exec-registry" aria-label="Executable tools">
      <li v-for="row in tools" :key="row.id" class="exec-registry-row">
        <button type="button" class="exec-tool-name models-cell-name" @click="openDetails(row)">{{ row.saved!.name }}</button>
        <button type="button" class="exec-details text-link" aria-label="Details" @click="openDetails(row)"><span class="exec-details-label">Details</span><span class="exec-details-arrow" aria-hidden="true">›</span></button>
        <div class="exec-row-meta">
          <span class="exec-row-hint">{{ unavailable[row.saved!.name] || row.hint || row.path }}</span>
          <div v-if="usage[row.saved!.name]?.length" class="exec-profile-column">
            <span class="exec-profile-label">Profiles</span>
            <ExecutableProfileBadges :names="usage[row.saved!.name]" @open-profile="emit('open-profiles', $event)" />
          </div>
          <span v-else class="exec-profile-column exec-profile-label">No profiles</span>
        </div>
      </li>
    </ul>
    <p v-if="error" class="profiles-error" role="alert">{{ error }}</p>
    </div>
  </Modal>
  <Modal :is-open="!!detail" :title="detail?.isNew ? 'Add executable' : detail?.saved?.name || 'Executable'" class-name="modal-wide executable-review" @close="closeDetail">
    <template #title-right>
      <Button v-if="detail?.saved && unavailable[detail.saved.name]" size="small" label="Recheck file" :loading="loading" :disabled="busy" @click="recheck(detail.saved.name)" />
      <Button v-else-if="detail?.saved && !detail.receipt" size="small" severity="secondary" label="Refresh help" :loading="detail.discovering" :disabled="busy || detail.discovering || hintDirty" @click="refresh(detail)" />
    </template>
    <div v-if="detail" class="review-content">
      <code class="registry-path">{{ detail.path }}</code>
      <details class="profiles-hint">
        <summary>How this runs</summary>
        Runs on the Shelley host, even in VM chats. Each run stops after 30 seconds or more than
        64 KiB of combined output. The environment is limited; PATH is /usr/local/bin:/usr/bin:/bin.
        Reading help runs --help and may also run -h.
      </details>
      <div v-if="detail.isNew && detail.name !== undefined">
        <label for="executable-name">Tool name</label>
        <InputText id="executable-name" v-model="detail.name" class="review-hint" :disabled="detail.discovering || busy"
          :invalid="!!nameError" aria-describedby="executable-name-note" :spellcheck="false"
          />
        <small id="executable-name-note" :class="{ 'models-error': nameError }">{{ nameError || 'Changing this name won’t rename the file.' }}</small>
      </div>
      <div v-if="detail.saved">
        <label for="executable-hint">Hint (optional)</label>
        <div class="hint-edit-row">
          <InputText id="executable-hint" v-model="detail.hint" class="review-hint"
            placeholder="When should Shelley use this tool?"
            :disabled="busy || detail.discovering || !!detail.receipt || !!unavailable[detail.saved.name]" />
          <Button v-if="hintDirty && !detail.receipt" size="small" label="Save hint" :loading="busy"
            :disabled="detail.discovering" @click="saveHint(detail)" />
        </div>
      </div>
      <p v-if="detail.saved && unavailable[detail.saved.name]" role="status">{{ unavailable[detail.saved.name] }}</p>
      <p v-if="detail.discovering" role="status">Reading help…</p>
      <p v-if="detail.helpError || error" class="models-error" role="alert">{{ detail.helpError || error }}</p>
      <p v-if="detail.refreshed && !detail.receipt">Up to date.</p>
      <template v-if="detail.descriptor && (detail.isNew || detail.receipt)">
        <template v-if="detail.receipt && detail.saved && detail.saved.help !== detail.descriptor.help">
          <small>Saved Help Text</small><pre class="help-text">{{ detail.saved.help }}</pre>
        </template>
        <small>{{ detail.saved ? 'Proposed Help Text' : 'Help Text' }}</small><pre class="help-text">{{ detail.descriptor.help }}</pre>
      </template>
      <details v-else-if="detail.saved">
        <summary>Saved help</summary><pre class="help-text">{{ detail.saved.help }}</pre>
      </details>
      <section v-if="detail.saved" class="review-profiles">
        <h3 class="advanced-settings-header">Profiles</h3>
        <p class="profiles-hint">{{ detail.receipt ? 'Save or discard help changes before granting access.' : 'Changes to tool access save immediately.' }}</p>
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
              :disabled="busy || loading || loadFailed || (on && (detail.discovering || !!detail.receipt || !!unavailable[detail.saved.name]))"
              @click="setGrant(profile.name, detail.saved.name, on)"
            >{{ on ? 'On' : 'Off' }}</button>
          </div>
        </div>
      </section>

      <div v-if="detail.isNew && detail.name !== undefined">
        <label for="executable-hint">Hint (optional)</label>
        <InputText id="executable-hint" v-model="detail.hint" class="review-hint" placeholder="When should Shelley use this tool?" :disabled="busy" />
      </div>
    </div>
    <template #footer>
      <div class="review-actions">
        <Button v-if="detail?.saved && !detail.receipt" class="exec-delete" text severity="danger" :label="deleting === detail.id ? 'Confirm delete' : 'Delete tool'" :disabled="busy || detail.discovering" @click="deleting === detail.id ? remove(detail) : deleting = detail.id" />
        <Button text severity="secondary" :label="detail?.isNew ? 'Cancel' : detail?.receipt ? 'Discard help changes' : hintDirty ? 'Discard hint' : 'Close'" @click="closeDetail" />
        <Button v-if="detail?.isNew && detail.helpError" label="Retry" @click="readHelp(detail)" />
        <Button v-if="detail?.receipt && !detail.discovering" :disabled="!!nameError" :label="detail.isNew ? 'Add tool' : 'Save help'" :loading="busy" @click="persist()" />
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
import { useProfiles } from "../composables/profiles";


const props = defineProps<{ isOpen: boolean }>();
const emit = defineEmits<{ close: []; "open-profiles": [name: string] }>();
type Descriptor = ExecutableTool;
type Draft = {
  id: number;
  name?: string;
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
const reservedNames = ref<string[]>([]);

const unavailable = ref<Record<string, string>>(Object.create(null));
const { profiles, reloadProfiles } = useProfiles();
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
const hintDirty = computed(() => !!detail.value?.saved && detail.value.hint.trim() !== (detail.value.saved.hint || ""));
const nameError = computed(() => {
  const name = detail.value?.name;
  if (name === undefined) return "";
  if (!/^[a-zA-Z0-9_-]{1,64}$/.test(name)) return "Use 1–64 letters, digits, underscores or hyphens.";
  if (reservedNames.value.includes(name)) return "Reserved for a built-in tool. Choose another name.";
  const match = tools.value.find(row => row.saved?.name === name);
  return match ? `Already used by ${match.path}. Choose another name.` : "";
});
const deleting = ref<number | null>(null);
function openDetails(row: Draft) { deleting.value = null; detail.value = { ...row }; }
async function recheck(name: string) {
  detail.value = null;
  await load();
  const row = tools.value.find(t => t.saved?.name === name);
  if (row && props.isOpen && !loadFailed.value) openDetails(row);
}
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
    const [snapshot] = await Promise.all([executableToolsApi.list(), reloadProfiles()]);

    unavailable.value = Object.assign(Object.create(null), snapshot.unavailable);
    revision.value = snapshot.revision;
    reservedNames.value = snapshot.reserved_names;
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
  if (!tool.saved || tool.discovering || hintDirty.value) return;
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
    const result = await executableToolsApi.help(tool.path, tool.hint, tool.name);
    tool.name = result.name;
    tool.descriptor = result;
    tool.receipt = result.receipt;
  } catch (err) {
    tool.helpError = err instanceof Error ? err.message : String(err);
  } finally {
    tool.discovering = false;
  }
}
async function saveHint(tool: Draft) {
  if (!tool.saved || busy.value || tool.discovering || tool.receipt) return;
  error.value = "";
  busy.value = true;
  try {
    const result = await executableToolsApi.setHint(tool.saved.name, tool.hint, revision.value);
    revision.value = result.revision;
    tool.saved = result.tool;
    tool.hint = result.tool.hint || "";
    tool.descriptor = result.tool;
    tool.refreshed = false;
    const row = tools.value.find(t => t.id === tool.id);
    if (row) {
      row.saved = result.tool;
      row.hint = result.tool.hint || "";
      row.descriptor = result.tool;
    }
  } catch (err) {
    if (err instanceof ApiError && err.status === 409) {
      deleting.value = null; detail.value = null;
      await load();
      if (!loadFailed.value) error.value = "The tool list changed. Nothing was saved. Review the updated list and try again.";
    } else error.value = String(err);
  } finally { busy.value = false; }
}
async function persist(removed?: Draft) {
  error.value = "";
  busy.value = true;
  try {
    const changed = detail.value?.receipt ? detail.value : null;
    await executableToolsApi.save({
      base_revision: revision.value,
      keep: tools.value.filter(t => t.id !== removed?.id && t.id !== changed?.id).map(t => t.saved!.name),
      receipts: changed ? [changed.receipt] : [],
      registration: changed?.isNew ? { name: changed.name!, hint: changed.hint } : undefined,
    });
    detail.value = null; deleting.value = null;
    if (changed?.isNew) await recheck(changed.name!);
    else await load();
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
.hint-edit-row { display:flex; align-items:center; gap:.5rem; }
.hint-edit-row .review-hint { flex:1; min-width:0; }
.exec-rule { width:100%; margin:.25rem 0 0; border:0; border-top:1px solid var(--border); }
.exec-registry { list-style:none; margin:0; padding:0; min-height:0; overflow:auto; }
.exec-registry-row { display:grid; grid-template-columns:minmax(0,1fr) auto auto; align-items:center; gap:.25rem 1rem; padding:.875rem 1rem; }
.exec-registry-row + .exec-registry-row { border-top:1px solid var(--border); }
.exec-tool-name { min-width:0; overflow:hidden; text-overflow:ellipsis; text-align:start; color:inherit; background:none; border:0; padding:0; font-size:inherit; cursor:pointer; }
.exec-tool-name:hover { text-decoration:underline; }
.exec-row-meta { display:contents; }
@media (min-width: 641px) {
  .exec-row-hint { grid-area:2/1; }
}
.exec-row-hint { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-size:var(--font-size-13); color:var(--text-secondary); }
.exec-profile-column { grid-area:1/2/3/3; display:grid; grid-template-columns:auto minmax(0,1fr); gap:.6rem; max-width:15rem; }
.exec-profile-label { font-size:var(--font-size-12); font-weight:500; line-height:1.375rem; color:var(--text-secondary); }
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
.exec-details { grid-area:1/3/3/4; appearance:none; background:none; border:0; padding:0; font:inherit; font-size:var(--font-size-13); cursor:pointer; }
.exec-delete { margin-inline-end:auto; }
@media (max-width: 640px) {
  .exec-registry-row { grid-template-columns:minmax(0,1fr) auto; gap:.15rem .7rem; padding:.55rem 1rem; }
  .exec-details { grid-column:2; grid-row:1 / 3; min-width:44px; min-height:44px; text-decoration:none; }
  .exec-details-label { display:none; }
  .exec-details-arrow { display:inline; font-size:1.2rem; }
  .exec-row-meta { display:grid; grid-column:1; grid-template-columns:minmax(0,1fr); gap:.15rem; }
  .exec-row-hint:empty { display:none; }
  .exec-profile-column { grid-area:auto/1; max-width:none; }
}
</style>
