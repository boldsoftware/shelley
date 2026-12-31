<!-- A project picked in the drawer, in the main pane: one bar, like a
     conversation's, with its name (a click renames it) and its settings tab,
     then its settings. -->
<template>
  <section class="project-view" data-testid="project-view">
    <div class="header">
      <div class="header-left">
        <Button
          class="btn-icon hide-on-desktop"
          text
          severity="secondary"
          icon="pi pi-bars"
          :aria-label="t('openConversations')"
          @click="emit('open-drawer')"
        />
        <Button
          v-if="isDrawerCollapsed"
          class="btn-icon show-on-desktop-only"
          text
          severity="secondary"
          icon="pi pi-angle-double-right"
          :aria-label="t('expandSidebar')"
          v-tooltip.top="t('expandSidebar')"
          @click="emit('toggle-drawer-collapse')"
        />
        <h1 v-if="project" class="app-bar-title header-title header-title-yields">
          <EditableTitle
            :text="project.name"
            :label="t('rename')"
            editable
            :placeholder="t('projectNamePlaceholder')"
            :check="workspace.projectNameCheck(project.name)"
            :submit="renameProject"
          />
        </h1>
        <ViewTabs v-if="project" :tabs="tabs" active="settings" :label="t('projectTabs')" />
      </div>
    </div>
    <p v-if="!project" class="text-secondary project-view-loading">{{ t("loading") }}</p>
    <ProjectSettings v-else :project="project" :renamed="() => renamed" />
  </section>
</template>

<script setup lang="ts">
import { computed } from "vue";
import Button from "primevue/button";
import EditableTitle from "./EditableTitle.vue";
import ViewTabs, { type ViewTab } from "./ViewTabs.vue";
import ProjectSettings from "./ProjectSettings.vue";
import { workspaceApi } from "../../services/workspace";
import { useWorkspace } from "../composables/workspace";
import { useI18n } from "../composables/i18n";

defineProps<{ isDrawerCollapsed: boolean }>();
const emit = defineEmits<{ "open-drawer": []; "toggle-drawer-collapse": [] }>();
const { t } = useI18n();
const workspace = useWorkspace();
// App keys this view by project.
const id = workspace.projectView.value!.id;
const project = computed(() => workspace.projectById(id));
const tabs = computed<ViewTab<"settings">[]>(() => [
  { key: "settings", icon: "pi-cog", title: t("projectSettingsTab") },
]);

// The latest rename, which saving the settings waits for.
let renamed = Promise.resolve();
function renameProject(name: string) {
  return (renamed = rename(name));
}
async function rename(name: string) {
  const saved = project.value;
  if (!saved) throw new Error("The project no longer exists.");
  // The saved project, renamed: the settings' unsaved edits stay unsaved.
  await workspaceApi.updateProject(saved.name, { ...saved, name });
  await workspace.refresh();
}
</script>

<style scoped>
.project-view {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  height: 100%;
  background: var(--bg-base);
}
.project-view-loading {
  margin: auto;
}
</style>
