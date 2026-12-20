<!-- Vue port of src/App.tsx. Owns global state: conversation list,
     current/viewed conversation, drawer, command palette + modals, ephemeral
     terminals, the global SSE stream, URL/slug sync, page title, and global
     keyboard shortcuts. Renders ConversationDrawer, ChatInterface,
     CommandPalette and the modals.

     Worker pool: the React App wrapped everything in @pierre/diffs
     WorkerPoolContextProvider. PatchTool.vue uses the @pierre/diffs SSR
     (synchronous) API and needs no worker pool, so no provider is rendered
     here. -->
<template>
  <!-- Loading gate. The stream can deliver the list before the first load
       has it and can pick the conversation to show (the URL's, say); showing
       the app then would open a new conversation's composer for the user to
       type into. -->
  <div v-if="!listLoaded || (loading && conversations.length === 0)" class="loading-container">
    <div class="loading-content">
      <div class="spinner" style="margin: 0 auto 1rem" />
      <p class="text-secondary">{{ t("loading") }}</p>
    </div>
  </div>

  <div v-else-if="error && conversations.length === 0" class="error-container">
    <div class="error-content">
      <p class="error-message" style="margin-bottom: 1rem">{{ error }}</p>
      <Button :label="t('retry')" @click="loadConversations" />
    </div>
  </div>

  <template v-else>
    <div v-if="error" class="error-banner" role="alert">
      <div class="error-banner-content">
        <span class="error-message">{{ error }}</span>
        <Button label="Dismiss" text @click="error = null" />
      </div>
    </div>
    <div v-if="workspace.error.value" class="error-banner" role="alert">
      <span>{{ workspace.error.value }}</span>
      <Button :label="t('retry')" text @click="retryWorkspace" />
    </div>
    <WorkspaceDialogs />
    <div v-if="banner" class="top-banner" :title="banner">{{ banner }}</div>
    <div v-if="uiUpdated" class="update-bar" role="status">
      {{ t("shelleyUpdated") }}
      <button type="button" class="text-button" @click="reloadPage">{{ t("reloadPage") }}</button>
    </div>
    <div class="app-container">
      <ConversationDrawer
        :is-open="drawerOpen"
        :is-collapsed="drawerCollapsed"
        :conversations="drawerConversations"
        :ephemeral-terminals="ephemeralTerminals"
        :current-conversation-id="drawerCurrentConversationId"
        :composer-projects="drawerComposerProjects"
        :viewed-conversation="viewedConversation"
        :show-active-trigger="showActiveTrigger"
        :message-sent-trigger="messageSentTrigger"
        v-model:nav-tab="navTab"
        :current-vm="currentVm"
        @select-vm="selectVm"
        @open="drawerOpen = true"
        @close="drawerOpen = false"
        @toggle-collapse="toggleDrawerCollapsed"
        @select-conversation="selectFromDrawer"
        @new-conversation="newConversation"
        @removed="handleConversationRemoved"
        @unarchived="handleConversationUnarchived"
        @renamed="handleConversationRenamed"
        :mark-unread="markUnread"
        @pointerenter="drawerHovered = true"
        @pointerleave="onDrawerPointerLeave"
      />

      <div class="main-content">
        <VmView
          v-if="currentVm"
          :name="currentVm"
          :tab="vmTab"
          :is-drawer-collapsed="drawerCollapsed"
          @show="showVmTab"
          @renamed="vmRenamed"
          @deleted="leaveVm"
          @open="openVm"
          @open-drawer="drawerOpen = true"
          @toggle-drawer-collapse="toggleDrawerCollapsed"
        />
        <ProjectView
          v-else-if="workspace.projectView.value"
          :key="workspace.projectView.value.id"
          :is-drawer-collapsed="drawerCollapsed"
          @open-drawer="drawerOpen = true"
          @toggle-drawer-collapse="toggleDrawerCollapsed"
        />
        <!-- Hidden, not unmounted, behind a VM or a project, so the chat
             keeps its scroll, draft and terminals. -->
        <ChatInterface
          v-show="!currentVm && !workspace.projectView.value"
          ref="chatInterfaceRef"
          :conversation-id="currentConversationId"
          :stream-status="streamStatus"
          :reconnect-nonce="reconnectNonce"
          :resource-statuses="Object.values(resourceStatuses)"
          :on-resource-status="applyResourceStatus"
          :hook-health="hookHealth"
          :on-hook-health="applyHookHealth"
          :on-troubleshoot-hook="troubleshootHook"
          :on-open-drawer="() => (drawerOpen = true)"
          :on-new-conversation="() => startNewConversation(shownProject())"
          :on-new-project-conversation="
            workspaceMode ? () => workspace.newProjectConversation(shownProject()) : undefined
          "
          :composer-project="composerProject"
          :on-select-composer-project="selectComposerProject"
          :is-assistant="workspace.isAssistant(currentConversationId)"
          :on-select-conversation="selectConversation"
          :on-archive-conversation="archiveFromChat"
          :on-mark-unread="markShownUnread"
          :current-conversation="currentConversation"
          :conversations="conversations"
          :on-conversation-update="updateConversation"
          :on-message-sent="handleMessageSent"
          :on-first-message="handleFirstMessage"
          :on-draft-created="onDraftCreated"
          :on-composer-input="onComposerInput"
          :on-composer-submit="onComposerSubmit"
          :on-composer-create="onComposerCreate"
          :most-recent-cwd="mostRecentCwd"
          :is-drawer-collapsed="drawerCollapsed"
          :on-toggle-drawer-collapse="toggleDrawerCollapsed"
          :open-diff-viewer-trigger="diffViewerTrigger"
          :open-git-graph-trigger="gitGraphTrigger"
          :open-terminal-trigger="terminalTrigger"
          :models-refresh-trigger="modelsRefreshTrigger"
          :cwd-sync-trigger="cwdSyncTrigger"
          :on-open-models-modal="(mode = 'manage') => (modelsModalMode = mode)"
          :on-open-mcp-servers-modal="() => (mcpServersModalOpen = true)"

          :on-open-file-finder="openFileFinder"
          :on-open-command-palette="() => (commandPaletteOpen = true)"
          :ephemeral-terminals="ephemeralTerminals"
          :set-ephemeral-terminals="setEphemeralTerminals"
          :on-terminal-attached="handleTerminalAttached"
          :on-terminal-scope-change="handleTerminalScopeChange"
          :on-terminal-close="handleTerminalClose"
          :navigate-user-message-trigger="navigateUserMessageTrigger"
          :scroll-to-bottom-trigger="conversationSelectionTrigger"
          :on-conversation-unarchived="handleConversationUnarchived"
          :external-comment-text="editorCommentText"
        />
      </div>

      <CommandPalette
        :is-open="commandPaletteOpen"
        :conversations="topLevelConversations"
        :current-conversation="currentConversation || null"
        :is-assistant="workspace.isAssistant(currentConversationId)"
        :has-cwd="commandPaletteHasCwd"
        :can-record-audio="chatInterfaceRef?.canRecordAudio ?? false"
        :can-record-screen="chatInterfaceRef?.canRecordScreen ?? false"
        @record="beginRecording"
        @edit-profiles="chatInterfaceRef?.editProfiles()"
        @close="onCommandPaletteClose"
        @new-conversation="
          () => {
            newConversation();
            commandPaletteOpen = false;
          }
        "
        @new-conversation-with-cwd="
          (cwd) => {
            startNewConversationWithCwd(cwd);
            commandPaletteOpen = false;
          }
        "
        @set-conversation-cwd="
          (cwd) => {
            setConversationCwd(cwd);
            commandPaletteOpen = false;
          }
        "
        @select-conversation="
          (c) => {
            selectConversation(c);
            commandPaletteOpen = false;
          }
        "
        @archive-conversation="archiveFromPalette"
        @open-diff-viewer="
          () => {
            diffViewerTrigger++;
            commandPaletteOpen = false;
          }
        "
        @open-git-graph="
          () => {
            gitGraphTrigger++;
            commandPaletteOpen = false;
          }
        "
        @open-terminal="
          () => {
            terminalTrigger++;
            commandPaletteOpen = false;
          }
        "
        @open-file-finder="openFileFinder"
        @open-models-modal="
          () => {
            modelsModalMode = 'manage';
            commandPaletteOpen = false;
          }
        "
        @open-executable-tools-modal="executableToolsModalOpen = true"
        @open-mcp-servers-modal="
          () => {
            mcpServersModalOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-integrations-modal="
          () => {
            integrationsModalOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-notifications-modal="
          () => {
            notificationsModalOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-live-settings="
          () => {
            liveSettingsOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-feature-flags-modal="
          () => {
            featureFlagsModalOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-secrets-modal="
          () => {
            secretsModal = { target: null };
            commandPaletteOpen = false;
          }
        "
        @open-favicon-emoji-picker="
          () => {
            faviconEmojiPickerOpen = true;
            commandPaletteOpen = false;
          }
        "
        @open-embed-modal="
          () => {
            embedModalOpen = true;
            commandPaletteOpen = false;
          }
        "
        @next-conversation="navigateToNextConversation"
        @previous-conversation="navigateToPreviousConversation"
        @next-user-message="navigateToNextUserMessage"
        @previous-user-message="navigateToPreviousUserMessage"
      />

      <ModelsModal
        :mode="modelsModalMode"
        @close="
          () => {
            modelsModalMode = null;
            focusMessageInputIfUnfocused();
          }
        "
        @models-changed="modelsRefreshTrigger++"
      />

      <ExecutableToolsModal
        :is-open="executableToolsModalOpen"
        @close="executableToolsModalOpen = false"
        @open-profiles="
          (name) => {
            executableToolsModalOpen = false;
            chatInterfaceRef?.editProfiles(name);
          }
        "
      />
      <McpServersModal
        :is-open="mcpServersModalOpen"
        :login-result="mcpLoginResult"
        @close="
          () => {
            mcpServersModalOpen = false;
            mcpLoginResult = null;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <IntegrationsModal
        :is-open="integrationsModalOpen"
        @open-models-modal="
          () => {
            integrationsModalOpen = false;
            modelsModalMode = 'manage';
          }
        "
        @close="
          () => {
            integrationsModalOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <LiveSettingsModal
        :is-open="liveSettingsOpen"
        @close="
          () => {
            liveSettingsOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <NotificationsModal
        :is-open="notificationsModalOpen"
        @close="
          () => {
            notificationsModalOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <FeatureFlagsModal
        :is-open="featureFlagsModalOpen"
        @close="
          () => {
            featureFlagsModalOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <SecretsModal
        :is-open="secretsModal !== null"
        :target="secretsModal?.target"
        @close="
          () => {
            secretsModal = null;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <FaviconEmojiPicker
        :is-open="faviconEmojiPickerOpen"
        @close="
          () => {
            faviconEmojiPickerOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <EmbedModal
        :is-open="embedModalOpen"
        @close="
          () => {
            embedModalOpen = false;
            focusMessageInputIfUnfocused();
          }
        "
      />

      <FileFinderModal
        :is-open="fileFinderOpen"
        :initial-dir="finderDir"
        :initial-dir-provisional="!currentConversation?.cwd"
        @close="fileFinderOpen = false"
        @select="openFileInEditor"
      />

      <EditableFileModal
        v-if="editorFilePath"
        :key="editorFilePath"
        :is-open="!!editorFilePath"
        :path="editorFilePath"
        :title="`Edit ${tildifyPath(editorFilePath)}`"
        :load-url="`/api/read-file?${machineParams(editorConversationId, { path: editorFilePath })}`"
        :conversation-id="editorConversationId"
        commentable
        @close="editorFilePath = null"
        @comment="onEditorComment"
      />

      <div v-if="drawerOpen" class="backdrop hide-on-desktop" @click="drawerOpen = false" />
    </div>

    <!-- Recomputation-counter overlay (performance-hud flag). -->
    <PerfHud v-if="perfHudEnabled" />
  </template>
</template>

<script setup lang="ts">
import { computed, reactive, onMounted, onUnmounted, provide, ref, watch, shallowRef } from "vue";
import ChatInterface from "./components/ChatInterface.vue";
import ProjectView from "./components/ProjectView.vue";
import VmView from "./components/VmView.vue";
import {
  devProdTabs,
  savedNavTab,
  saveNavTab,
  vmFromPath,
  vmPath,
  vmTabFromPath,
  type NavTab,
  type VmTab,
} from "../services/exeVms";
import type { RecordingMode } from "./components/recordingDestination";
import { isImeComposing } from "../utils/imeComposing";
import { conversationTitle } from "../utils/conversationTitle";
import { comboMatches, hasOpenDialog, MENU_COMBOS, terminalOwnsKey } from "../utils/menuShortcuts";
import ConversationDrawer from "./components/ConversationDrawer.vue";
import CommandPalette from "./components/CommandPalette.vue";
import ModelsModal from "./components/ModelsModal.vue";
import ExecutableToolsModal from "./components/ExecutableToolsModal.vue";
import McpServersModal from "./components/McpServersModal.vue";
import IntegrationsModal from "./components/IntegrationsModal.vue";
import NotificationsModal from "./components/NotificationsModal.vue";
import LiveSettingsModal from "./components/LiveSettingsModal.vue";
import FeatureFlagsModal from "./components/FeatureFlagsModal.vue";
import EmbedModal from "./components/EmbedModal.vue";
import SecretsModal from "./components/SecretsModal.vue";
import FaviconEmojiPicker from "./components/FaviconEmojiPicker.vue";
import FileFinderModal from "./components/FileFinderModal.vue";
import EditableFileModal from "./components/EditableFileModal.vue";
import Button from "primevue/button";
import type { EphemeralTerminal } from "./components/terminalTypes";
import { focusMessageInputIfUnfocused } from "../utils/focusMessageInput";
import { tildifyPath } from "../utils/tildify";
import { resolveAbsPath } from "../utils/absPath";
import {
  type Conversation,
  type ConversationWithState,
  type ConversationListPatchEvent,
  type ResourceKind,
  type ResourceStatus,
  type HookHealthStatus,
  type ChatRequest,
} from "../types";
import { api, ApiError, machineParams } from "../services/api";
import { ReadMarks } from "../utils/readMarks";
import { hookDiagnosticPrompt } from "../utils/hookHealth";
import {
  absorbUnreachable,
  serverReachable,
  serverUnreachable,
  unreachableSince,
} from "../services/serverReachability";
import { startActivityHeartbeat } from "../services/activityHeartbeat";
import { startTurnSeen } from "../services/turnSeen";
import { applyCustomizations } from "./composables/customizations";
import { btwStore } from "../services/btwStore";
import { messageStore } from "../services/messageStore";
import {
  reduceConversationListPatch,
  type ConversationListState,
} from "../services/conversationListStream";
import { connectGlobalStream, type StreamStatus } from "../services/globalStream";
import { loadCachedDraft } from "../services/draftCache";
import { workspaceMode } from "../utils/workspaceMode";
import { errorMessage } from "../utils/errorMessage";
import { handleNotificationEvent } from "../services/notifications";
import { initialDrawerCollapsed, saveDrawerCollapsedPreference } from "../utils/drawerStartup";
import { perfCount } from "../utils/perf";
import { storedSelectedCwd, storeSelectedCwd } from "../utils/selectedCwd";
import { useI18n } from "./composables/i18n";
import {
  ConversationsListKey,
  CurrentConversationIdKey,
  navigateToConversationSlug,
} from "./composables/subagentLive";
import { UiUpdatedKey } from "./composables/uiUpdated";
import {
  COMPOSER_ROW_ID,
  ComposerPreviewKey,
  composerProjects,
  composerRowId,
  withComposerRow,
  type ComposerRow,
} from "../utils/composerRow";
import { provideOpenFileEditor } from "./composables/fileEditor";
import { useFeatureFlag } from "./composables/featureFlags";
import { useMobileDrawerSwipe } from "./composables/mobileDrawerSwipe";
import WorkspaceDialogs from "./components/WorkspaceDialogs.vue";
import {
  createWorkspace,
  projectPage,
  projectViewFromPath,
  projectViewPath,
} from "./composables/workspace";
import type { ActionRunSummary } from "../services/workspace";
import PerfHud from "./components/PerfHud.vue";
import { setFaviconStatus } from "../services/favicon";
import { useJudged } from "./composables/conversationActivity";
import { anyTaskRunning } from "../utils/workingConversations";
import { bookmarkletRecordRequests } from "./composables/bookmarklet";

const perfHudEnabled = useFeatureFlag("performance-hud");

const { t } = useI18n();

// ---- URL/slug helpers ----
function isGeneratedId(slug: string | null): boolean {
  if (!slug) return true;
  return /^c[a-z0-9]+$/i.test(slug);
}
function getSlugFromPath(): string | null {
  const path = window.location.pathname;
  if (path.startsWith("/c/")) {
    const slug = path.slice(3);
    if (slug) return slug;
  }
  return null;
}
function isNewPath(): boolean {
  return window.location.pathname === "/new";
}

// Captured BEFORE render so URL-updating effects don't clobber it.
const initialSlugFromUrl = getSlugFromPath();
// A brand-new-conversation draft composed offline never reaches the server
// (createDraft fails), so it survives only in localStorage under the "new"
// slot. On reopen we land on "/" and would otherwise auto-select the most
// recent conversation, orphaning that text. Detect a pending non-empty cached
// draft so startup can keep the user in the new-conversation view instead.
// In workspace mode "/" is the Assistant's, not the most recent conversation.
function hasPendingNewDraft(): boolean {
  return !workspaceMode && !!loadCachedDraft(null)?.value.trim();
}
const initialIsNew = isNewPath() || (!getSlugFromPath() && hasPendingNewDraft());

// Former slugs the URL was resolved through, to the conversation each found:
// canonicalizing one keeps the link's ?message_id= and #fragment.
const slugAliases = new Map<string, string>();

function updateUrlWithSlug(conversation: Conversation | undefined) {
  const currentSlug = getSlugFromPath();
  // In workspace mode the Assistant lives at "/".
  const assistant = !!conversation && workspace.isPinnedAssistant(conversation.conversation_id);
  let newSlug: string | null = null;
  if (assistant) {
    newSlug = null;
  } else if (conversation?.slug && !isGeneratedId(conversation.slug)) {
    newSlug = conversation.slug;
  } else if (conversation) {
    // Drafts, and new conversations until their slug arrives.
    newSlug = conversation.conversation_id;
  }
  if (currentSlug !== newSlug) {
    if (newSlug) {
      const suffix =
        currentSlug === conversation?.conversation_id ||
        (currentSlug && slugAliases.get(currentSlug) === conversation?.conversation_id)
          ? window.location.search + window.location.hash
          : "";
      window.history.replaceState({}, "", `/c/${newSlug}${suffix}`);
    }
    // A link to the Assistant keeps its ?message_id= and #fragment.
    else if (assistant)
      window.history.replaceState({}, "", "/" + window.location.search + window.location.hash);
    else window.history.replaceState({}, "", "/");
  }
}

// The path conversation's page lives at: in workspace mode the Assistant's is "/".
function conversationPath(conversation: Conversation) {
  return workspace.isPinnedAssistant(conversation.conversation_id)
    ? "/"
    : `/c/${conversation.slug && !isGeneratedId(conversation.slug) ? conversation.slug : conversation.conversation_id}`;
}

function updatePageTitle(conversation: Conversation | undefined) {
  const hostname = window.__SHELLEY_INIT__?.hostname;
  const parts: string[] = [];
  if (conversation?.slug && !isGeneratedId(conversation.slug))
    parts.push(conversationTitle(conversation.slug));
  if (hostname) parts.push(hostname);
  parts.push("Shelley Agent");
  document.title = parts.join(" - ");
}

const banner = window.__SHELLEY_INIT__?.banner;
// The server runs a newer UI build; the page reloads once hidden.
const uiUpdated = ref(false);
provide(UiUpdatedKey, uiUpdated);
const reloadPage = () => window.location.reload();

// ---- state ----
const conversations = shallowRef<ConversationWithState[]>([]);
const drawerList = shallowRef<ConversationWithState[]>([]);
let drawerFrame: number | null = null;
const readMarks = reactive(new ReadMarks());

const currentConversationId = ref<string | null>(null);
// Subagent tool widgets (SubagentTool.vue) join their slug against the live
// conversation list to show what the subagent is doing right now.
provide(ConversationsListKey, conversations);
provide(CurrentConversationIdKey, currentConversationId);
const viewedConversation = ref<Conversation | null>(null);
// A VM from the sidebar's prod tab, shown at /vm/<name> instead of the
// conversation (which stays selected underneath).
// The dev/prod tabs are workspace mode's, with the dev-prod-tabs flag.
const currentVm = ref<string | null>(devProdTabs ? vmFromPath(window.location.pathname) : null);
const vmTab = ref(vmTabFromPath(window.location.pathname));
const navTab = ref<NavTab>(!devProdTabs ? "dev" : currentVm.value ? "prod" : savedNavTab());
watch(navTab, saveNavTab);
function selectVm(name: string) {
  drawerOpen.value = false;
  workspace.projectView.value = null;
  if (currentVm.value === name) return;
  currentVm.value = name;
  vmTab.value = "settings";
  window.history.pushState({}, "", vmPath(name, "settings"));
}
function showVmTab(tab: VmTab) {
  if (!currentVm.value || vmTab.value === tab) return;
  vmTab.value = tab;
  window.history.pushState({}, "", vmPath(currentVm.value, tab));
}
// A renamed VM keeps its view under its new name.
function vmRenamed(name: string) {
  currentVm.value = name;
  window.history.replaceState({}, "", vmPath(name, vmTab.value));
}
// A new VM, e.g. a copy, opens on the same tab.
function openVm(name: string) {
  currentVm.value = name;
  window.history.pushState({}, "", vmPath(name, vmTab.value));
}
// A deleted VM leaves for the conversation behind it.
function leaveVm() {
  currentVm.value = null;
  window.history.replaceState({}, "", behindPath());
}
// Loaded alongside the conversation list, and again on workspace_changed;
// a failure shows in workspace.error.
const workspace = createWorkspace((run: ActionRunSummary) => {
  if (run.status !== "succeeded" || run.conversation_id !== currentConversationId.value) return;
  void api
    .getConversationBySlug(run.conversation_id)
    .then((conversation) => {
      if (conversation && currentConversationId.value === run.conversation_id)
        viewedConversation.value = conversation;
    })
    .catch((err: unknown) => {
      workspace.error.value = errorMessage(err);
    });
});
const refreshWorkspace = () => void workspace.refresh().catch(() => {});
const judged = useJudged();
// Workspace mode's favicon shows a dot while any task runs.
if (workspaceMode)
  watch(
    () => anyTaskRunning(conversations.value, workspace.data.value?.runs ?? [], judged.value),
    (running) => setFaviconStatus(running ? "working" : "ready"),
    { immediate: true },
  );

workspace.projectView.value = projectViewFromPath(window.location.pathname);
const drawerOpen = ref(false);
// A project's view takes the main pane at its own path: opening it closes
// the mobile drawer and a VM's page; choosing a conversation, a new one or a
// VM closes it.
watch(workspace.projectView, (view) => {
  if (!view) return;
  drawerOpen.value = false;
  currentVm.value = null;
  const path = projectViewPath(view);
  if (window.location.pathname !== path) window.history.pushState({}, "", path);
});
// A project that doesn't exist (any more) leaves for the conversation
// behind; one without a page shows its settings, at their path.
watch([workspace.projectView, workspace.data], ([view, data]) => {
  if (!view || !data) return;
  const project = workspace.projectById(view.id);
  if (!project) {
    workspace.projectView.value = null;
    window.history.replaceState({}, "", behindPath());
  } else if (view.tab === "page" && !projectPage(project)) {
    const settings = { id: view.id, tab: "settings" } as const;
    window.history.replaceState({}, "", projectViewPath(settings));
    workspace.projectView.value = settings;
  }
});
// The path of the conversation behind a VM's page or a project's view.
function behindPath() {
  const behind = viewedConversation.value;
  return behind ? conversationPath(behind) : "/new";
}
useMobileDrawerSwipe(drawerOpen);
watch(drawerOpen, (open) => {
  if (!open || !window.matchMedia("(max-width: 767px)").matches) return;
  document.querySelector<HTMLTextAreaElement>('[data-testid="message-input"]')?.blur();
});
// The drawer starts expanded unless the user collapsed it last time.
const drawerCollapsed = ref(initialDrawerCollapsed(localStorage));
const commandPaletteOpen = ref(false);
const diffViewerTrigger = ref(0);
const gitGraphTrigger = ref(0);
const terminalTrigger = ref(0);
const modelsModalMode = ref<"manage" | "add" | null>(null);
// The MCP login callback redirects to /?mcp_login=NAME, with &mcp_error=MSG if
// it failed (or only ?mcp_error=MSG): show that in the MCP Servers dialog.
const mcpLoginResult = ref(takeMcpLoginResult());
const executableToolsModalOpen = ref(false);
const mcpServersModalOpen = ref(mcpLoginResult.value !== null);
function takeMcpLoginResult() {
  const url = new URL(window.location.href);
  const name = url.searchParams.get("mcp_login");
  const error = url.searchParams.get("mcp_error");
  if (name === null && error === null) return null;
  url.searchParams.delete("mcp_login");
  url.searchParams.delete("mcp_error");
  window.history.replaceState(window.history.state, "", url);
  return { name, error };
}
const integrationsModalOpen = ref(false);
const notificationsModalOpen = ref(false);
const liveSettingsOpen = ref(false);
const featureFlagsModalOpen = ref(false);
const embedModalOpen = ref(false);
// Open, on the secret whose pill was clicked if any.
const secretsModal = ref<{ target: string | null } | null>(null);
// Secret pills (SecretPill.vue, markdownRender.ts) are in rendered HTML too.
function openSecretPill(event: MouseEvent) {
  const pill = (event.target as Element | null)?.closest?.<HTMLElement>(".secret-pill");
  if (!pill?.dataset.secretId) return;
  event.preventDefault();
  secretsModal.value = { target: pill.dataset.secretId };
}
const faviconEmojiPickerOpen = ref(false);
// Fuzzy file finder (Cmd/Ctrl+P) + the generic editor it opens.
const fileFinderOpen = ref(false);
const editorFilePath = ref<string | null>(null);
// The conversation whose VM the edited file is on; undefined for this host.
const editorConversationId = ref<string | undefined>();
// Comment submitted from the file editor's comment mode, to be injected into
// the chat message input. Fresh object per submit so the watcher always fires.
const editorCommentText = ref<{ text: string } | null>(null);
const modelsRefreshTrigger = ref(0);
const cwdSyncTrigger = ref(0);
const navigateUserMessageTrigger = ref(0);
const conversationSelectionTrigger = ref(0);
const loading = ref(true);
// The first load has the conversation list, or has failed.
const listLoaded = ref(false);
const error = ref<string | null>(null);
const ephemeralTerminals = ref<EphemeralTerminal[]>([]);
const streamStatus = ref<StreamStatus>("connected");
// Server-wide low disk and memory notices. Each (re)connect's snapshot
// replaces them all, disk first, which also fixes the display order. It drops
// kinds the server no longer monitors and is accepted even with older
// revisions: those only order statuses of one kind from one server process,
// and a transition that could not be persisted (e.g. the disk was full) is
// lost on restart.
const resourceStatuses = ref<Partial<Record<ResourceKind, ResourceStatus>>>({});
function replaceResourceStatuses(statuses: ResourceStatus[]) {
  resourceStatuses.value = Object.fromEntries(statuses.map((status) => [status.kind, status]));
}
function applyResourceStatus(status: ResourceStatus) {
  const current = resourceStatuses.value[status.kind];
  if (current && status.revision < current.revision) return;
  resourceStatuses.value = { ...resourceStatuses.value, [status.kind]: status };
}
const hookHealth = ref<HookHealthStatus | null>(null);
function applyHookHealth(status: HookHealthStatus) {
  if (hookHealth.value && status.revision < hookHealth.value.revision) return;
  hookHealth.value = status;
}
const reconnectNonce = ref(0);
const showActiveTrigger = ref(0);
const messageSentTrigger = ref(0);

// ---- non-reactive refs ----
let initialSlugResolved = false;
let conversationListHash: string | null = null;
let globalStreamHandle: { forceReconnect: () => void; close: () => void } | null = null;

// setEphemeralTerminals supports both array and updater-function forms (parity
// with React's setState) so ChatInterface can call it like the React prop.
function setEphemeralTerminals(
  next: EphemeralTerminal[] | ((prev: EphemeralTerminal[]) => EphemeralTerminal[]),
) {
  ephemeralTerminals.value = typeof next === "function" ? next(ephemeralTerminals.value) : next;
}

// termId is null for a terminal the server ran without a persistent session.
function handleTerminalAttached(id: string, termId: string | null, closeOnExit: boolean) {
  setEphemeralTerminals((prev) =>
    prev.map((tm) =>
      tm.id !== id
        ? tm
        : termId === null
          ? { ...tm, unpersisted: true }
          : { ...tm, termId, closeOnExit },
    ),
  );
}

// Applied only after the server has persisted the new scope.
function handleTerminalScopeChange(id: string, conversationId: string | null) {
  setEphemeralTerminals((prev) =>
    prev.map((tm) => (tm.id === id ? { ...tm, conversationId } : tm)),
  );
}

function handleTerminalClose(id: string) {
  setEphemeralTerminals((prev) => {
    const tm = prev.find((x) => x.id === id);
    if (tm && tm.termId) {
      fetch(`/api/terminals/${encodeURIComponent(tm.termId)}`, { method: "DELETE" }).catch((err) =>
        console.warn("failed to delete terminal:", err),
      );
    }
    return prev.filter((x) => x.id !== id);
  });
}

// ---- composer row ----
// The new conversation or draft being composed here, shown in the drawer ahead
// of the server's list (see composerRow.ts). Changes only at milestones; the
// live text is a separate ref that just the composer's drawer row reads, so a
// keystroke doesn't re-render the drawer.
const composer = shallowRef<ComposerRow | null>(null);
const composerText = ref("");
let composerCwd: string | null = null;
// An unused placeholder, left by opening another row, stays (unselected) while
// the pointer is over the drawer, so rows don't shift under it mid-click.
const lingering = shallowRef<ComposerRow | null>(null);
let drawerHovered = false;
function onDrawerPointerLeave() {
  drawerHovered = false;
  lingering.value = null;
}
// Ids listed when a request creating the composed conversation went out, while
// any is pending (see withComposerRow).
const creating = shallowRef<ReadonlySet<string> | null>(null);
let pendingCreates = 0;
provide(ComposerPreviewKey, {
  rowId: computed(() =>
    composer.value && composer.value.sent === null ? composerRowId(composer.value) : null,
  ),
  text: composerText,
  leavable: computed(() => {
    const row = composer.value;
    return (
      row?.id === null &&
      row.sent === null &&
      creating.value === null &&
      !composerText.value.trim() &&
      conversations.value.some((c) => !c.parent_conversation_id)
    );
  }),
});
const drawerConversations = computed(() => {
  const rows = drawerList.value.map((c) =>
    readMarks.unreadTime(c)
      ? { ...c, unread: true, unread_at: readMarks.unreadMark(c.conversation_id) }
      : c,
  );
  const list = withComposerRow(rows, composer.value, creating.value);
  return lingering.value ? withComposerRow(list, lingering.value, null) : list;
});
const drawerCurrentConversationId = computed(() =>
  currentVm.value || workspace.projectView.value
    ? null
    : (currentConversationId.value ?? (composer.value ? COMPOSER_ROW_ID : null)),
);
const drawerComposerProjects = computed(() => composerProjects([composer.value, lingering.value]));
function newComposer(id: string | null, cwd: string | null, project: string): ComposerRow {
  return { id, cwd, project, startedAt: new Date().toISOString(), sent: null, listed: false };
}
// The project the composition on screen starts its conversation in, "" for
// none: chosen with a project's +, or in the status bar (workspace mode).
const composerProject = computed(() => {
  const row = composer.value;
  return workspaceMode && row?.sent === null && row.id === currentConversationId.value
    ? row.project
    : "";
});
function selectComposerProject(project: string) {
  const id = currentConversationId.value;
  const row =
    composer.value?.id === id
      ? composer.value
      : newComposer(id, currentConversation.value?.cwd ?? null, "");
  composer.value = { ...row, project };
}
// The project of what's on screen: the composition's, or the conversation's.
function shownProject(): string {
  return composerProject.value || (workspace.projectFor(currentConversationId.value)?.name ?? "");
}
// The new-conversation view is a draft from the moment it opens; opening
// another conversation ends the composition.
watch(
  [currentConversationId, loading],
  ([id, isLoading]) => {
    const row = composer.value;
    if (id === null) {
      if (isLoading || row?.id === null) return;
      lingering.value = null;
      composer.value = newComposer(null, composerCwd, "");
    } else if (row && row.id !== id) {
      const unused = row.id === null && row.sent === null && !composerText.value.trim();
      if (unused && drawerHovered) lingering.value = row;
      composer.value = null;
    }
  },
  { immediate: true },
);
watch([conversations, composer], ([list, row]) => {
  if (row?.id && !row.listed && list.some((c) => c.conversation_id === row.id)) {
    composer.value = { ...row, listed: true };
  }
});

// Returns a function to call when the create request settles.
function onComposerCreate(): () => void {
  if (pendingCreates++ === 0) {
    creating.value = new Set(conversations.value.map((c) => c.conversation_id));
  }
  return () => {
    if (--pendingCreates === 0) creating.value = null;
  };
}

function onComposerInput(text: string, cwd: string | null) {
  composerCwd = cwd;
  const row = composer.value;
  if (row?.sent != null) return;
  composerText.value = text;
  const id = currentConversationId.value;
  if (row && row.id === id) {
    if (row.cwd !== cwd) composer.value = { ...row, cwd };
  } else if (id !== null) {
    composer.value = newComposer(id, cwd, ""); // an opened draft
  }
}

// Returns a function that undoes the submission if the send fails.
function onComposerSubmit(text: string, cwd: string | null): () => void {
  const id = currentConversationId.value;
  const row = composer.value?.id === id ? composer.value : newComposer(id, cwd, "");
  const submitted = { ...row, sent: text };
  composer.value = submitted;
  return () => {
    const current = composer.value;
    if (current?.startedAt === submitted.startedAt && current.sent !== null) {
      composer.value = { ...current, sent: null };
    }
  };
}

// ---- derived ----
const topLevelConversations = computed(() =>
  conversations.value.filter((c) => !c.parent_conversation_id),
);

const currentConversation = computed<ConversationWithState | undefined>(() => {
  const found = conversations.value.find(
    (conv) => conv.conversation_id === currentConversationId.value,
  );
  if (found) return found;
  if (viewedConversation.value?.conversation_id === currentConversationId.value) {
    return {
      ...viewedConversation.value,
      working: false,
      subagent_count: 0,
      running_background_jobs: 0,
      max_sequence_id: 0,
    } as ConversationWithState;
  }
  return undefined;
});

const openUnreadTime = computed(() => {
  const c = currentConversation.value;
  return c && drawerCurrentConversationId.value === c.conversation_id ? readMarks.ackTime(c) : 0;
});
const pendingReads = new Set<string>();

async function acknowledgeOpenConversation() {
  const time = openUnreadTime.value;
  const id = currentConversationId.value;
  const key = `${id} ${time}`;
  if (!id || !time || pendingReads.has(key) || document.hidden || !document.hasFocus()) return;
  pendingReads.add(key);
  try {
    readMarks.read(await api.acknowledgeConversationRead(id, time));
  } finally {
    pendingReads.delete(key);
  }
}
// Two conversations can be unread through the same time.
watch([currentConversationId, openUnreadTime], acknowledgeOpenConversation);
// Showing another conversation (or none) ends the hold of a mark set while
// the shown one was open; opening that one again reads it.
watch(drawerCurrentConversationId, () => readMarks.release());

async function markUnread(id: string) {
  if (readMarks.marking.has(id)) return;
  readMarks.marking.add(id);
  try {
    readMarks.mark(await api.markConversationUnread(id), drawerCurrentConversationId.value);
  } finally {
    readMarks.marking.delete(id);
  }
}
// The shown conversation's "Mark as unread", while it is read. Workspace
// mode's Assistant row shows no unread state, so it has none.
const markShownUnread = computed(() => {
  const c = currentConversation.value;
  return c &&
    drawerCurrentConversationId.value === c.conversation_id &&
    !c.is_draft &&
    !c.archived &&
    !workspace.isPinnedAssistant(c.conversation_id) &&
    !readMarks.unreadTime(c)
    ? async () => {
        try {
          await markUnread(c.conversation_id);
        } catch (err) {
          console.error("Failed to mark conversation unread:", err);
        }
      }
    : undefined;
});

const mostRecentCwd = computed(() => {
  const conversation = currentConversation.value?.cwd
    ? currentConversation.value
    : topLevelConversations.value[0];
  return conversation?.git_worktree_root || conversation?.cwd;
});

const commandPaletteHasCwd = computed(
  () =>
    !!(
      currentConversation.value?.cwd ||
      mostRecentCwd.value ||
      storedSelectedCwd() ||
      window.__SHELLEY_INIT__?.default_cwd
    ),
);

// Directory the fuzzy file finder searches: the current conversation's cwd,
// else the last-used/most-recent cwd, else the server default, else $HOME.
const finderDir = computed(
  () =>
    currentConversation.value?.cwd ||
    mostRecentCwd.value ||
    storedSelectedCwd() ||
    window.__SHELLEY_INIT__?.default_cwd ||
    "",
);

// ---- navigation ----
function navigateToNextConversation() {
  const list = topLevelConversations.value;
  if (list.length === 0) return;
  const currentIndex = list.findIndex((c) => c.conversation_id === currentConversationId.value);
  const nextIndex = currentIndex < 0 ? 0 : Math.min(currentIndex + 1, list.length - 1);
  const next = list[nextIndex];
  currentConversationId.value = next.conversation_id;
  viewedConversation.value = next;
}
function navigateToPreviousConversation() {
  const list = topLevelConversations.value;
  if (list.length === 0) return;
  const currentIndex = list.findIndex((c) => c.conversation_id === currentConversationId.value);
  const prevIndex = currentIndex < 0 ? 0 : Math.max(currentIndex - 1, 0);
  const prev = list[prevIndex];
  currentConversationId.value = prev.conversation_id;
  viewedConversation.value = prev;
}
function navigateToNextUserMessage() {
  navigateUserMessageTrigger.value = Math.abs(navigateUserMessageTrigger.value) + 1;
}
function navigateToPreviousUserMessage() {
  navigateUserMessageTrigger.value = -(Math.abs(navigateUserMessageTrigger.value) + 1);
}

// ---- conversation list patch handling ----
// The conversation list and the hash it was produced under are a single
// coupled value: the patch stream is a strict old_hash->new_hash chain, so a
// patch may only be applied to the exact list its old_hash describes. The
// reactive `conversations` ref is the template's source of truth; we mirror it
// (plus the hash) into listState and only ever advance both together via
// commitListState. This matches the React app's coupled {list, hash} state so
// neither client can apply a patch built against new state onto a stale list.
function listStateNow(): ConversationListState {
  return { list: conversations.value, hash: conversationListHash };
}

function commitListState(next: ConversationListState) {
  conversations.value = next.list;
  conversationListHash = next.hash;
  if (drawerFrame === null) {
    drawerFrame = requestAnimationFrame(() => {
      drawerFrame = null;
      drawerList.value = conversations.value;
    });
  }
}

function recoverConversationListStream() {
  conversationListHash = null;
  globalStreamHandle?.forceReconnect();
}

function handleConversationListPatch(event: ConversationListPatchEvent) {
  perfCount("app.listPatch");
  const prev = conversations.value;
  const result = reduceConversationListPatch(listStateNow(), event);
  if (!result.ok) {
    if (result.reason === "hash-mismatch") {
      console.warn("conversation list patch hash mismatch; recovering via reconnect", {
        eventOldHash: result.eventOldHash,
        currentHash: conversationListHash,
      });
    } else {
      console.error(
        "failed to apply conversation list patch; recovering via reconnect",
        result.error,
        { patch: event.patch, prevLen: prev.length },
      );
    }
    recoverConversationListStream();
    return;
  }
  for (const removedId of result.removedIds) {
    const removed = prev.find((conversation) => conversation.conversation_id === removedId);
    void messageStore.delete(removedId);
    btwStore.clear(removedId, removed?.parent_conversation_id ?? undefined);
  }
  const previousSequence = new Map(
    prev.map((conv) => [conv.conversation_id, conv.max_sequence_id]),
  );
  messageStore.seedMaxSequenceIdsKnown(result.state.list);
  for (const conv of result.state.list) {
    // Seed from `working` — the list's authoritative working flag, which the
    // drawer indicator also renders — so the status bar and the conversation
    // list (the source of truth) never disagree.
    // A fast turn can publish only its final idle snapshot. Wake the chat
    // to clear its optimistic working indicator even if the store was idle.
    const prevSeq = previousSequence.get(conv.conversation_id);
    const completedWhileIdle = !conv.working && conv.max_sequence_id > (prevSeq ?? 0);
    messageStore.setAgentWorking(conv.conversation_id, conv.working, completedWhileIdle);
  }
  commitListState(result.state);
}

// ---- initial slug resolution ----
async function resolveInitialSlug(convs: Conversation[]): Promise<Conversation | null> {
  if (initialSlugResolved) return null;
  initialSlugResolved = true;
  const urlSlug = initialSlugFromUrl;
  if (!urlSlug) return null;
  const existingConv = convs.find((c) => c.slug === urlSlug || c.conversation_id === urlSlug);
  if (existingConv) return existingConv;
  try {
    const conv = await api.getConversationBySlug(urlSlug);
    if (conv) {
      slugAliases.set(urlSlug, conv.conversation_id);
      return conv;
    }
  } catch (err) {
    console.error("Failed to resolve slug:", err);
  }
  window.history.replaceState({}, "", "/");
  return null;
}

let loadWhenReachable = false;
// Shelley answers again (e.g. restarted), seen by a poll before the stream's
// next retry: reconnect the stream now, and load what failed meanwhile.
watch(unreachableSince, (since) => {
  if (since !== null) return;
  if (streamStatus.value !== "connected") globalStreamHandle?.forceReconnect();
  if (loadWhenReachable) void loadConversations();
});

async function loadConversations() {
  loadWhenReachable = false;
  try {
    loading.value = true;
    error.value = null;
    const snapshot = await api.getConversationsSnapshot();
    messageStore.seedMaxSequenceIdsKnown(snapshot.conversations);
    const activeIds = snapshot.conversations.map((c) => c.conversation_id);
    void messageStore.pruneStale(activeIds, 7 * 24 * 60 * 60 * 1000);
    const streamHash = conversationListHash;
    if (!streamHash) {
      commitListState({ list: snapshot.conversations, hash: snapshot.hash });
    }
    const currentList = streamHash ? conversations.value : snapshot.conversations;
    listLoaded.value = true;
    const topLevel = currentList.filter((c) => !c.parent_conversation_id);

    const slugConv = await resolveInitialSlug(currentList);
    if (slugConv) {
      currentConversationId.value = slugConv.conversation_id;
      viewedConversation.value = slugConv;
    } else if (!initialIsNew && workspaceMode) {
      await selectAssistant();
    } else if (!initialIsNew && topLevel.length > 0) {
      currentConversationId.value = topLevel[0].conversation_id;
      viewedConversation.value = topLevel[0];
    }
  } catch (err) {
    // Shown once for the page; loads again when Shelley answers.
    if (absorbUnreachable(err)) {
      loadWhenReachable = true;
      return;
    }
    console.error("Failed to load conversations:", err);
    // The server's reason (e.g. a full disk) beats a generic line.
    error.value = err instanceof ApiError ? err.message : t("failedToLoadConversations");
  } finally {
    loading.value = false;
    listLoaded.value = true;
  }
}

// Retry from the workspace banner: in workspace mode a page that couldn't
// open the Assistant for want of the workspace loads again.
function retryWorkspace() {
  if (workspaceMode && !currentConversationId.value && !initialIsNew) void loadConversations();
  else refreshWorkspace();
}

// Shows the Assistant at "/" on load and on back/forward; it needs the
// workspace, which loads next to the conversation list. It leaves a VM
// from /vm/<name> on screen: the Assistant is selected beneath it.
async function selectAssistant() {
  if (!workspace.data.value) await workspace.refresh();
  const id = workspace.data.value?.assistant_id;
  if (!id) throw new Error("The workspace did not provide an Assistant");
  const assistant =
    conversations.value.find((conversation) => conversation.conversation_id === id) ??
    (await api.getConversationBySlug(id));
  if (!assistant) throw new Error("Assistant could not be loaded");
  currentConversationId.value = assistant.conversation_id;
  viewedConversation.value = assistant;
}

// ---- conversation actions ----
// A new conversation starts in the project of what's on screen.
function newConversation() {
  if (workspaceMode) workspace.newProjectConversation(shownProject());
  else void startNewConversation("");
}
watch(workspace.newConversationRequest, (request) => {
  if (request) void startNewConversation(request.project);
});

async function startNewConversation(project: string): Promise<boolean> {
  error.value = null;
  const conversation = currentConversation.value;
  let cwd = conversation?.git_worktree_root || conversation?.cwd;
  // Conversations opened outside the list (e.g. archived ones) have no git metadata.
  if (
    cwd &&
    !conversations.value.some((c) => c.conversation_id === conversation?.conversation_id)
  ) {
    try {
      const directory = await api.listDirectory(cwd);
      if (currentConversationId.value !== conversation?.conversation_id) return false;
      if (directory.error) throw new Error(directory.error);
      cwd = directory.git_worktree_root || cwd;
    } catch (err) {
      if (currentConversationId.value !== conversation?.conversation_id) return false;
      error.value = err instanceof Error ? err.message : "Failed to resolve working directory";
      return false;
    }
  }
  if (cwd) {
    storeSelectedCwd(cwd);
  }
  currentConversationId.value = null;
  viewedConversation.value = null;
  currentVm.value = null;
  workspace.projectView.value = null;
  // An unsent new conversation's row stays, now in project.
  const row = composer.value;
  lingering.value = null;
  composer.value =
    row?.id === null && row.sent === null
      ? { ...row, project }
      : newComposer(null, composerCwd, project);
  window.history.replaceState({}, "", "/new");
  drawerOpen.value = false;
  return true;
}

function startNewConversationWithCwd(cwd: string | null) {
  if (cwd) storeSelectedCwd(cwd);
  currentConversationId.value = null;
  viewedConversation.value = null;
  currentVm.value = null;
  workspace.projectView.value = null;
  window.history.replaceState({}, "", "/new");
  drawerOpen.value = false;
  cwdSyncTrigger.value++;
}

// Back to the unused new conversation left in the drawer, as it was.
function reopenLingering() {
  const row = lingering.value;
  lingering.value = null;
  if (row) composer.value = row;
  startNewConversationWithCwd(row?.cwd ?? null);
}

function setConversationCwd(cwd: string) {
  storeSelectedCwd(cwd);
  const conv =
    conversations.value.find((c) => c.conversation_id === currentConversationId.value) ||
    (viewedConversation.value?.conversation_id === currentConversationId.value
      ? viewedConversation.value
      : null);
  if (conv?.is_draft) {
    api.updateDraft(conv.conversation_id, { cwd }).catch((err) => {
      console.debug("Could not persist draft cwd (likely already promoted):", err);
    });
  }
  cwdSyncTrigger.value++;
}

function selectConversation(conversation: Conversation) {
  // The composer's placeholder row is the view already on screen, unless it
  // is one left lingering.
  if (conversation.conversation_id === COMPOSER_ROW_ID) {
    if (composer.value?.id === null) drawerOpen.value = false;
    else reopenLingering();
    return;
  }
  if (currentVm.value || workspace.projectView.value) {
    currentVm.value = null;
    workspace.projectView.value = null;
    window.history.pushState({}, "", conversationPath(conversation));
  }
  conversationSelectionTrigger.value++;
  currentConversationId.value = conversation.conversation_id;
  viewedConversation.value = conversation;
  drawerOpen.value = false;
}

async function troubleshootHook(status: HookHealthStatus) {
  const draft = await api.createDraft({ draft: hookDiagnosticPrompt(status) });
  navigateToConversationSlug(encodeURIComponent(draft.conversation_id));
}

// Picking a conversation (or the Assistant) in the drawer focuses the composer. The
// clicked row/link takes focus itself, which would make the composer's
// autofocus defer to it; release it so focus falls back to <body>. If the
// composer is still disabled while loading, its autoFocus watch retries.
function selectFromDrawer(conversation: Conversation) {
  const active = document.activeElement;
  if (
    active instanceof HTMLElement &&
    active.closest(".conversation-item, .workspace-assistant-row")
  ) {
    active.blur();
  }
  selectConversation(conversation);
  focusMessageInputIfUnfocused();
}

function toggleDrawerCollapsed() {
  drawerCollapsed.value = !drawerCollapsed.value;
  saveDrawerCollapsedPreference(drawerCollapsed.value, localStorage);
}

function updateConversation(updatedConversation: Conversation) {
  if (updatedConversation.conversation_id === currentConversationId.value) {
    viewedConversation.value = updatedConversation;
  }
}

function handleMessageSent(conversationId: string) {
  // Writing in a conversation reads it, as opening it does.
  if (conversationId === readMarks.held) readMarks.release();
  if (conversationId === currentConversationId.value) messageSentTrigger.value++;
}

// An archived or deleted row left the drawer; if it was open, open its neighbor.
function handleConversationRemoved(conversationId: string, nextConversation?: Conversation | null) {
  const wasOpen = drawerCurrentConversationId.value === conversationId;
  if (conversationId !== COMPOSER_ROW_ID) {
    void messageStore.delete(conversationId);
    btwStore.clear(conversationId);
  }
  if (!wasOpen) return;
  if (nextConversation?.conversation_id === COMPOSER_ROW_ID) {
    reopenLingering();
    return;
  }
  const next =
    nextConversation ??
    conversations.value.find(
      (conv) => conv.conversation_id !== conversationId && !conv.parent_conversation_id,
    ) ??
    null;
  if (!next) {
    startNewConversationWithCwd(null);
    return;
  }
  // A deleted placeholder goes at once rather than lingering under the pointer.
  if (conversationId === COMPOSER_ROW_ID) composer.value = null;
  currentConversationId.value = next.conversation_id;
  viewedConversation.value = next;
}

function handleConversationUnarchived(conversation: Conversation) {
  if (conversation.conversation_id === currentConversationId.value) {
    viewedConversation.value = conversation;
  }
  showActiveTrigger.value++;
}

function handleConversationRenamed(conversation: Conversation) {
  if (conversation.conversation_id === currentConversationId.value) {
    viewedConversation.value = conversation;
  }
}

async function archiveFromChat(conversationId: string) {
  if (workspace.isPinnedAssistant(conversationId)) throw new Error("Assistant cannot be archived");
  await workspace.confirmArchive(conversationId, async () => {
    await api.archiveConversation(conversationId);
    handleConversationRemoved(conversationId);
  });
}

async function archiveFromPalette(conversationId: string) {
  if (workspace.isPinnedAssistant(conversationId)) return;
  try {
    await workspace.confirmArchive(conversationId, async () => {
      await api.archiveConversation(conversationId);
      handleConversationRemoved(conversationId);
    });
  } catch (err) {
    console.error("Failed to archive conversation:", err);
  }
}

function onDraftCreated(conversation: Conversation) {
  // The conversation-list patch can arrive after createDraft resolves. Keep
  // the returned draft as the current fallback before changing ids so
  // ChatInterface sees is_draft immediately and skips message loading without
  // fabricating an empty complete message cache.
  const id = conversation.conversation_id;
  const row = composer.value;
  composer.value =
    row && (row.id === null || row.id === id)
      ? { ...row, id }
      : newComposer(id, conversation.cwd, "");
  viewedConversation.value = conversation;
  currentConversationId.value = id;
}

function onCommandPaletteClose() {
  commandPaletteOpen.value = false;
  focusMessageInputIfUnfocused();
}

// Open the fuzzy file finder (also reachable via the command palette).
function openFileFinder() {
  commandPaletteOpen.value = false;
  fileFinderOpen.value = true;
}

// Finder selected a file: close it and open the generic editor on that path.
function openFileInEditor(absPath: string) {
  fileFinderOpen.value = false;
  editorFilePath.value = absPath;
  editorConversationId.value = undefined;
}

// Open any file in the editor modal, from anywhere in the tree (patch tool
// cards, etc.). A successful patch records an absolute path, but a failed one
// carries only the path the agent passed, which may be relative; resolve those
// against the same directory the file finder searches (the conversation's cwd,
// else the last-used one). /api/read-file requires a clean absolute path.
provideOpenFileEditor((path: string, onVm?: boolean) => {
  if (!onVm) {
    const abs = resolveAbsPath(path, finderDir.value);
    if (abs) openFileInEditor(abs);
    return;
  }
  // On the conversation's VM, whose directory is its cwd.
  const abs = resolveAbsPath(path, currentConversation.value?.cwd || "");
  if (!abs || !currentConversationId.value) return;
  editorFilePath.value = abs;
  editorConversationId.value = currentConversationId.value;
});

// A comment submitted from the file editor's comment mode: hand it to
// ChatInterface for injection into the message input.
function onEditorComment(text: string) {
  editorCommentText.value = { text };
}

async function handleFirstMessage(
  message: string,
  model: string,
  cwd?: string,
  conversationOptions?: ChatRequest["conversation_options"],
  skills?: string[],
  keepFoundSecrets?: boolean,
) {
  // The composer row stands in for the new conversation until the response
  // names it.
  const typed = composer.value?.id === null ? composer.value : null;
  // A conversation started from a project's profile is in that project.
  const row = typed ?? newComposer(null, cwd ?? null, conversationOptions?.profile ?? "");
  const pending: ComposerRow = { ...row, sent: row.sent ?? message };
  composer.value = pending;
  const settle = onComposerCreate();
  try {
    const response = await api.sendMessageWithNewConversation({
      message,
      model,
      cwd,
      conversation_options: conversationOptions,
      skills,
      keep_found_secrets: keepFoundSecrets || undefined,
    });
    const newConversationId = response.conversation_id;
    // The conversation list's patches can beat the response: a first turn
    // they already reported ended stays ended (no later patch would say so).
    const listed = conversations.value.find((c) => c.conversation_id === newConversationId);
    messageStore.setAgentWorking(newConversationId, listed?.working ?? true);
    if (composer.value === pending) {
      composer.value = { ...pending, id: newConversationId };
    }
    currentConversationId.value = newConversationId;
    handleMessageSent(newConversationId);
  } catch (err) {
    if (composer.value === pending) composer.value = typed && { ...typed, sent: null };
    console.error("Failed to send first message:", err);
    error.value = err instanceof Error ? err.message : "Failed to send message";
    throw err;
  } finally {
    settle();
  }
}

const chatInterfaceRef = ref<InstanceType<typeof ChatInterface> | null>(null);
function beginRecording(mode: RecordingMode) {
  // The palette can open over another modal; don't hide a live recorder behind it.
  if (document.querySelector(':is([role="dialog"], [role="alertdialog"]):not(.command-palette-overlay *)')) return;
  commandPaletteOpen.value = false;
  void chatInterfaceRef.value?.beginRecording(mode);
}
// Nor behind a VM or a project.
watch(bookmarkletRecordRequests, () => {
  if (!currentVm.value && !workspace.projectView.value) beginRecording("microphone");
});

// ---- global keyboard shortcuts (incl. Ctrl+M chord) ----
let chordPending = false;
let chordTimer: number | null = null;
function clearChord() {
  chordPending = false;
  if (chordTimer !== null) {
    clearTimeout(chordTimer);
    chordTimer = null;
  }
}
const isMac = navigator.platform.toUpperCase().includes("MAC");

// Intercept Escape before fullscreen viewers' window capture handlers.
function capturePaletteEscape(e: KeyboardEvent) {
  if (!commandPaletteOpen.value || e.key !== "Escape" || isImeComposing(e)) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  onCommandPaletteClose();
}

function handleKeyDown(e: KeyboardEvent) {
  if (e.defaultPrevented || isImeComposing(e) || terminalOwnsKey(e)) {
    clearChord();
    return;
  }
  if (!chordPending && !e.ctrlKey && !e.metaKey && !e.altKey) return;
  const dialogOpen = hasOpenDialog();
  if (dialogOpen) clearChord();
  const recordingMode = comboMatches(e, MENU_COMBOS.recordAudio)
    ? "microphone"
    : comboMatches(e, MENU_COMBOS.recordScreen)
      ? "screen"
      : null;
  if (recordingMode) {
    e.preventDefault();
    clearChord();
    if (!e.repeat) beginRecording(recordingMode);
    return;
  }

  if (chordPending) {
    clearChord();
    if (e.key === "n" || e.key === "N") {
      e.preventDefault();
      navigateToNextUserMessage();
      return;
    }
    if (e.key === "p" || e.key === "P") {
      e.preventDefault();
      navigateToPreviousUserMessage();
      return;
    }
    return;
  }

  if (!dialogOpen && e.ctrlKey && !e.metaKey && !e.altKey && (e.key === "m" || e.key === "M")) {
    e.preventDefault();
    chordPending = true;
    chordTimer = window.setTimeout(clearChord, 1500);
    return;
  }

  if (isMac && e.ctrlKey && !e.metaKey) return;
  const modifierPressed = isMac ? e.metaKey : e.ctrlKey;

  if (modifierPressed && e.key === "k") {
    e.preventDefault();
    commandPaletteOpen.value = !commandPaletteOpen.value;
    return;
  }

  // Cmd/Ctrl+P opens the fuzzy file finder (overrides the browser's print
  // shortcut, which all major browsers let us preventDefault).
  if (comboMatches(e, MENU_COMBOS.editFile)) {
    e.preventDefault();
    fileFinderOpen.value = true;
    return;
  }

  if (dialogOpen) return;

  if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.key === "ArrowDown") {
    e.preventDefault();
    navigateToNextConversation();
    return;
  }

  if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.key === "ArrowUp") {
    e.preventDefault();
    navigateToPreviousConversation();
    return;
  }
}

// ---- popstate (back/forward + SubagentTool navigation) ----
async function handlePopState() {
  currentVm.value = devProdTabs ? vmFromPath(window.location.pathname) : null;
  vmTab.value = vmTabFromPath(window.location.pathname);
  workspace.projectView.value = projectViewFromPath(window.location.pathname);
  if (currentVm.value || workspace.projectView.value) return;
  if (isNewPath()) {
    currentConversationId.value = null;
    viewedConversation.value = null;
    return;
  }
  const slug = getSlugFromPath();
  if (!slug && !workspaceMode) return;
  if (!slug) {
    try {
      await selectAssistant();
    } catch (err) {
      error.value = errorMessage(err);
    }
    return;
  }
  const existingConv = conversations.value.find(
    (c) => c.slug === slug || c.conversation_id === slug,
  );
  if (existingConv) {
    currentConversationId.value = existingConv.conversation_id;
    viewedConversation.value = existingConv;
    return;
  }
  try {
    const conv = await api.getConversationBySlug(slug);
    if (conv) {
      currentConversationId.value = conv.conversation_id;
      viewedConversation.value = conv;
    }
  } catch (err) {
    console.error("Failed to navigate to conversation:", err);
  }
}

// ---- page title + URL sync ----
watch(
  [
    currentConversationId,
    viewedConversation,
    conversations,
    currentVm,
    workspace.projectView,
    workspace.data,
  ],
  () => {
    const view = workspace.projectView.value;
    const page = currentVm.value || (view && (workspace.projectById(view.id)?.name ?? "Project"));
    if (page) {
      const hostname = window.__SHELLEY_INIT__?.hostname;
      document.title = [page, hostname, "Shelley Agent"].filter(Boolean).join(" - ");
      return;
    }
    // The conversation its header shows: a cached copy of a renamed one
    // would put its old slug back in the URL.
    const currentConv = currentConversation.value;
    if (currentConv) {
      updatePageTitle(currentConv);
      updateUrlWithSlug(currentConv);
    }
  },
  { deep: false },
);

// ---- lifecycle ----
let stopActivityHeartbeat: (() => void) | null = null;
// Spares the user pushes for turn ends they watch.
const shownConversationId = computed(() =>
  drawerCurrentConversationId.value === currentConversationId.value
    ? currentConversationId.value
    : null,
);
let turnSeen: ReturnType<typeof startTurnSeen> | null = null;
watch(shownConversationId, () => turnSeen?.shownChanged());
onMounted(() => {
  turnSeen = startTurnSeen({
    shown: () => shownConversationId.value,
    rendered: (id) => messageStore.peek(id)?.maxSequenceId ?? -1,
    subscribe: (id, cb) => messageStore.subscribe(id, cb),
    post: (id, seq) =>
      void api.seeConversation(id, seq).catch((err) => console.warn("Failed to mark seen:", err)),
  });
  turnSeen.shownChanged();
  document.addEventListener("visibilitychange", acknowledgeOpenConversation);
  window.addEventListener("focus", acknowledgeOpenConversation);
  // Shelley restarts into an installed binary only once the user is idle.
  stopActivityHeartbeat = startActivityHeartbeat();
  // Hydrate persistent terminals from the server.
  let cancelled = false;
  fetch("/api/terminals")
    .then((r) => (r.ok ? r.json() : []))
    .then(
      (
        rows: Array<{
          id: string;
          command: string;
          close_on_exit: boolean;
          cwd: string;
          conversation_id: string | null;
          created_at: string;
        }>,
      ) => {
        if (cancelled || !Array.isArray(rows) || rows.length === 0) return;
        setEphemeralTerminals((prev) => {
          const have = new Set(prev.map((tm) => tm.termId).filter(Boolean));
          const restored: EphemeralTerminal[] = rows
            .filter((r) => !have.has(r.id))
            .map((r) => ({
              id: r.id,
              termId: r.id,
              command: r.command,
              closeOnExit: r.close_on_exit,
              cwd: r.cwd,
              conversationId: r.conversation_id ?? null,
              createdAt: new Date(r.created_at || Date.now()),
            }));
          return [...restored, ...prev];
        });
      },
    )
    .catch((err) => console.warn("failed to fetch persistent terminals:", err));
  terminalsHydrationCancel = () => {
    cancelled = true;
  };

  loadConversations();
  refreshWorkspace();

  globalStreamHandle = connectGlobalStream({
    getHash: () => conversationListHash,
    onListPatch: handleConversationListPatch,
    onConversationReads: (reads) => readMarks.snapshot(reads, drawerCurrentConversationId.value),
    onConversationRead: (read) => readMarks.read(read),
    onConversationUnread: (mark) => readMarks.mark(mark, drawerCurrentConversationId.value),
    onNotificationEvent: (event) => {
      handleNotificationEvent(event);
      if (event.type === "agent_done" && event.sequence_id)
        turnSeen?.turnEnded(event.conversation_id, event.sequence_id);
    },
    onModelsChanged: () => modelsRefreshTrigger.value++,
    onWorkspaceChanged: refreshWorkspace,
    onCustomizations: applyCustomizations,
    onStatusChange: (status) => {
      streamStatus.value = status;
      if (status === "connected") serverReachable();
      else serverUnreachable();
      // No opening frame yet to read the model catalog on: read it anyway.
      if (status !== "connected" && !modelsRefreshTrigger.value) modelsRefreshTrigger.value++;
    },
    onResourceSnapshot: replaceResourceStatuses,
    onResourceStatus: applyResourceStatus,
    onHookHealthSnapshot: (status) => (hookHealth.value = status),
    onHookHealth: applyHookHealth,
    onStaleBuild: () => (uiUpdated.value = true),
    onReconnect: () => {
      readMarks.reconnected();
      reconnectNonce.value++;
      refreshWorkspace();
    },
  });

  window.addEventListener("keydown", capturePaletteEscape, true);
  document.addEventListener("keydown", handleKeyDown);
  document.addEventListener("click", openSecretPill);
  window.addEventListener("popstate", handlePopState);
});

let terminalsHydrationCancel: (() => void) | null = null;

onUnmounted(() => {
  if (drawerFrame !== null) cancelAnimationFrame(drawerFrame);
  document.removeEventListener("visibilitychange", acknowledgeOpenConversation);
  window.removeEventListener("focus", acknowledgeOpenConversation);
  stopActivityHeartbeat?.();
  turnSeen?.stop();
  terminalsHydrationCancel?.();
  globalStreamHandle?.close();
  globalStreamHandle = null;
  window.removeEventListener("keydown", capturePaletteEscape, true);
  document.removeEventListener("keydown", handleKeyDown);
  document.removeEventListener("click", openSecretPill);
  window.removeEventListener("popstate", handlePopState);
  clearChord();
});
</script>
