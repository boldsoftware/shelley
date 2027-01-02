<!-- Vue port of components/ChatInterface.tsx. The main chat shell: message
     list (via Message.vue), streaming/tool-progress, composer, context-usage
     bar, terminal/diff/git panels, model/thinking pickers, compaction, TOC,
     scroll behavior. Preserves the e2e DOM/ARIA/CSS contract. -->
<template>
  <div
    ref="chatRootRef"
    class="full-height flex flex-col"
    :class="{ 'compact-composer': compactComposer }"
    @click="onConversationLinkClick"
  >
    <!-- Header -->
    <div class="header">
      <div class="header-left">
        <Button
          class="btn-icon hide-on-desktop"
          text
          severity="secondary"
          :aria-label="t('openConversations')"
          @click="props.onOpenDrawer()"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M4 6h16M4 12h16M4 18h16"
            />
          </svg>
        </Button>

        <Button
          v-if="isDrawerCollapsed && onToggleDrawerCollapse"
          class="btn-icon show-on-desktop-only"
          text
          severity="secondary"
          :aria-label="t('expandSidebar')"
          v-tooltip.top="t('expandSidebar')"
          @click="onToggleDrawerCollapse && onToggleDrawerCollapse()"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M13 5l7 7-7 7M5 5l7 7-7 7"
            />
          </svg>
        </Button>

        <h1
          class="app-bar-title header-title"
          :title="currentConversation?.slug || 'Shelley'"
        >
          <EditableTitle
            :text="displayTitle"
            :label="t('rename')"
            :editable="titleEditable"
            :submit="renameFromTitle"
          /><template v-if="currentConversation?.archived"> (archived)</template>
        </h1>
      </div>

      <div class="header-actions">
        <button
          v-if="htmlViews && views.length > 0"
          type="button"
          class="btn-icon chat-workspace-action hide-on-desktop"
          :aria-label="viewLabel"
          :title="viewLabel"
          :aria-pressed="!!activeView"
          @click="toggleView"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="18" height="18" aria-hidden="true">
            <rect x="3" y="4" width="18" height="16" rx="2" />
            <path d="M15 4v16" />
          </svg>
        </button>

        <!-- Overflow menu (PrimeVue Popover + Select) -->
        <ChatOverflowMenu
          :git-actions="gitActions"
          :chat-graph="canOpenChatGraph"
          :show-directory="isMobile && !isAssistant"
          :cwd="currentConversation?.cwd || selectedCwd"
          :links="links"
          :can-archive="canArchive"
          :can-mark-unread="!!onMarkUnread"
          :archive-note="workspace.archiveNote(conversationId)"
          :can-export="!!(conversationId && messages.length > 0)"
          :has-update="hasUpdate"
          :message-user="messageUserEnabled"
          @open-command-palette="props.onOpenCommandPalette?.()"
          @open-directory-picker="showDirectoryPicker = true"
          @open-diffs="openWorkspaceReview('diff')"
          @open-git-graph="openChatGraph"
          @open-terminal="openInAppTerminal"
          @open-external-link="openExternalLink"
          @archive="archiveFromMenu"
          @mark-unread="onMarkUnread?.()"
          @export="openExport"
          @edit-agents-md="showAgentsMdEditor = true"
          @edit-file="props.onOpenFileFinder?.()"
          @open-mcp-servers="props.onOpenMcpServersModal?.()"

          @check-version="openVersionModal"
        >
          <template #after-terminal>
            <button
              v-if="htmlViews && views.length > 0"
              type="button"
              class="btn-icon chat-workspace-action"
              :aria-label="viewLabel"
              :title="viewLabel"
              :aria-pressed="!!activeView"
              @click="toggleView"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="18" height="18" aria-hidden="true">
                <rect x="3" y="4" width="18" height="16" rx="2" />
                <path d="M15 4v16" />
              </svg>
            </button>
          </template>
          <template v-if="isMobile" #models="{ hide }">
            <ModelPicker
              class="overflow-menu-item model-picker-menu"
              :models="models"
              :selected-model="selectedModel"
              :thinking-level="statusContentProps.thinkingLevel"
              :disabled="conversationWorking || sending"
              :disabled-reason="conversationWorking ? t('modelSwitchBusy') : undefined"
              :refreshing="refreshingModels"
              :knob="knob"
              @select-model="
                conversationLive ? switchConversationModel($event) : setSelectedModel($event)
              "
              @select-combination="
                (model, level) =>
                  conversationLive
                    ? switchConversationCombination(model, level)
                    : setSelectedCombination(model, level)
              "
              @thinking-change="
                conversationLive
                  ? switchConversationThinkingLevel($event)
                  : setThinkingLevel($event)
              "
              @manage-models="
                hide();
                props.onOpenModelsModal?.();
              "
              @refresh-models="handleRefreshModels"
            >
              <template #value="{ label, badge }">
                <WorkspaceActionIcon action="model" class="chat-menu-icon" />
                {{ t("model") }}
                <span class="overflow-menu-cwd" :title="label">{{ label }}</span>
                <span v-if="badge" class="model-picker-custom-badge" :title="badge.title">{{
                  badge.label
                }}</span>
              </template>
            </ModelPicker>
          </template>
          <button
            type="button"
            class="btn-icon live-call-trigger"
            :class="{ 'is-active': voicePhase !== 'idle' }"
            :disabled="
              voicePhase === 'idle' &&
              (!!currentConversation?.archived ||
                !canSendWithModel(selectedModel, readyModelIds, providerIds))
            "
            :aria-label="headerCallLabel"
            :title="headerCallLabel"
            data-testid="live-call-header"
            @click="onHeaderCallClick"
          >
            <svg fill="currentColor" viewBox="0 0 24 24" width="18" height="18" aria-hidden="true">
              <path
                :transform="voicePhase !== 'idle' ? 'rotate(135 12 12)' : undefined"
                d="M6.62 10.79a15.05 15.05 0 0 0 6.59 6.59l2.2-2.2a1 1 0 0 1 1.02-.24c1.12.37 2.33.57 3.57.57a1 1 0 0 1 1 1V20a1 1 0 0 1-1 1C10.61 21 3 13.39 3 4a1 1 0 0 1 1-1h3.5a1 1 0 0 1 1 1c0 1.25.2 2.45.57 3.57a1 1 0 0 1-.25 1.02l-2.2 2.2Z"
              />
            </svg>
          </button>
          <button
            class="btn-new"
            :aria-label="t('newConversation')"
            @click="onNewConversationClick"
          >
            <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="chat-icon-1rem">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                :stroke-width="2"
                d="M12 4v16m8-8H4"
              />
            </svg>
          </button>
        </ChatOverflowMenu>
      </div>
    </div>

    <ProjectHeader
      :conversation-id="conversationId"
      :busy="conversationWorking || sending"
      :archived="!!currentConversation?.archived"
      :assignable="
        !!currentConversation?.user_initiated &&
        !currentConversation.parent_conversation_id &&
        !currentConversation.external_conversation_id
      "
    />

    <!-- Messages area -->
    <div class="messages-area-wrapper" :aria-busy="loading">
      <div
        ref="messagesContainerRef"
        class="messages-container scrollable"
        @click.capture="conversationToc?.openPhraseLinks($event)"
      >
        <div v-if="!loading || renderingConversation" ref="messagesListRef" class="messages-list">
          <!-- empty state -->
          <div
            v-if="
              conversationOptions.kind !== 'search' &&
              messages.length === 0 &&
              liveExchangeTurns.length === 0
            "
            class="empty-state"
          >
            <div class="empty-state-content">
              <p class="text-base chat-welcome-text">
                <template v-for="(part, i) in welcomeParts" :key="i">
                  <strong v-if="part === '{hostname}'">{{ hostname }}</strong>
                  <a
                    v-else-if="part === '{openSourceLink}'"
                    href="https://github.com/boldsoftware/shelley/"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="chat-welcome-link"
                    >{{ t("welcomeOpenSource") }}</a
                  >
                  <a
                    v-else-if="part === '{customizeLink}'"
                    href="https://shelley.dev/#customization"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="chat-welcome-link"
                    >{{ t("welcomeCustomize") }}</a
                  >
                  <a
                    v-else-if="part === '{docsLink}'"
                    href="https://exe.dev/docs/proxy"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="chat-welcome-link"
                    >docs</a
                  >
                  <a
                    v-else-if="part === '{proxyLink}'"
                    :href="proxyURL"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="chat-welcome-link"
                    >{{ proxyURL }}</a
                  >
                  <template v-else>{{ part }}</template>
                </template>
              </p>
              <PvMessage
                v-if="modelAction"
                severity="warn"
                class="no-models-message no-models-message-add"
              >
                <p class="no-models-title">{{ noModelErrorMessage() }}</p>
                <button type="button" class="no-models-add-link" @click="actOnModelBanner">
                  {{ t(modelAction) }}
                </button>
              </PvMessage>
              <p
                v-if="!modelAction && !isAssistant && voicePhase === 'idle'"
                class="text-sm chat-secondary-text"
              >
                {{
                  t(
                    canSendWithModel(selectedModel, readyModelIds, providerIds)
                      ? "sendOrTalkToStart"
                      : "sendMessageToStart",
                  )
                }}
              </p>
            </div>
          </div>
          <div
            v-if="hasOlder && !loading"
            ref="topSentinelRef"
            data-testid="older-messages-sentinel"
            style="height: 1px; overflow-anchor: none"
            aria-hidden="true"
          />
          <!-- generations -->
          <template v-for="block in renderModel" :key="`gen-${block.generation}`">
            <div v-if="block.divider" class="generation-divider">
              <span
                >New generation started — older messages are retained here but no longer sent to the
                LLM.</span
              >
            </div>
            <div :class="block.sectionClass">
              <div
                v-if="block.modelBar.model || block.systemPrompts.length > 0"
                class="generation-context"
                data-testid="generation-context"
              >
                <SystemPromptView
                  v-for="(sp, index) in block.systemPrompts.length ? block.systemPrompts : [null]"
                  :key="sp?.key ?? block.modelBar.key"
                  :message="sp?.message"
                >
                <template v-if="index === 0 && conversationOptions.subagent_profile && conversationOptions.subagent_profile !== 'Default'" #profile>
                  <span class="generation-context-item">
                    <span class="generation-context-icon" aria-hidden="true">⚡</span>
                    <span class="generation-context-copy">
                      <span class="generation-context-label">Profile:</span>
                      <button type="button" class="msg-modelchange-chip msg-modelchange-to profile-context-chip" @click="editProfiles(conversationOptions.subagent_profile)">
                        +{{ conversationOptions.subagent_profile }}
                      </button>
                    </span>
                  </span>
                </template>
                <ModelBar
                  v-if="index === 0"
                  :key="block.modelBar.key"
                  :model="block.modelBar.model"
                  :models-used="block.modelBar.modelsUsed"
                  :models="models"
                  :thinking-level="conversationThinkingLevel"
                />
                </SystemPromptView>
              </div>
              <ChunkHost
                v-for="chunk in block.chunks"
                :key="chunk.key"
                :chunk="chunk"
                :conversation-id="conversationId"
                :on-open-diff-viewer="handleOpenDiffViewer"
                :on-comment-text-change="setDiffCommentText"
                :on-fork="forkHandler"
              />
            </div>
          </template>
          <!-- streaming preview -->
          <div
            v-if="showStreamingPreview || showStreamingThinking"
            class="message message-agent streaming-message"
          >
            <div class="message-content" data-testid="message-content">
              <ThinkingContent v-if="showStreamingThinking" :thinking="streamingThinking" />
              <div
                v-if="showStreamingPreview && markdownMode === 'off'"
                class="whitespace-pre-wrap break-words"
              >
                <InlineText :text="streamingText" rewrite-localhost-links /><span
                  class="streaming-cursor"
                  >▊</span
                >
              </div>
              <div v-else-if="showStreamingPreview" class="streaming-markdown">
                <MarkdownContent
                  :text="streamingText"
                  rewrite-localhost-links
                  defer-code-highlighting
                />
                <span class="streaming-cursor">▊</span>
              </div>
            </div>
          </div>
          <ActionRunsTail :conversation-id="conversationId" :messages="messages" />
          <!-- Durable queued items render in their exact server order. Working
               and failed transcriptions get a specialized card; ready
               transcriptions are ordinary queued user-message ghosts. -->
          <template v-for="qm in visibleQueuedGhosts" :key="`queued-${qm.id}`">
            <TranscriptionTask
              v-if="queuedTranscriptionTaskState(qm)"
              :path="queuedTranscriptionPath(qm)"
              :state="queuedTranscriptionTaskState(qm)!"
              :error="qm.error"
              :context="qm.transcription?.context"
              :user-data="qm.user_data"
              @stop="cancelQueuedMessage(qm.id)"
              @retry="retryQueuedMessage(qm.id)"
              @cancel="cancelQueuedMessage(qm.id)"
            />
            <QueuedGhostMessage
              v-else
              :queued="qm"
              :on-send-now="
                conversationId && qm.id === queueMenu.clockId && queueMenu.headId
                  ? sendQueuedMessageNow.bind(null, queueMenu.headId)
                  : undefined
              "
              :send-now-pending="sendingQueuedNow === queueMenu.headId"
              :on-cancel="conversationId ? cancelQueuedMessage : undefined"
              :on-cancel-all="
                conversationId && queueMenu.cancelAll ? cancelQueuedMessages : undefined
              "
            />
          </template>
          <LiveExchange
            v-if="voicePhase !== 'idle'"
            v-show="liveExchangeTurns.length > 0"
            :turns="liveExchangeTurns"
            :origin-title="liveExchangeOriginTitle"
            @return-to-call="liveVoiceRef?.returnToCall()"
          />

          <ArchiveFinishedChat
            v-if="finishedChat && onArchiveConversation"
            :key="finishedChat.message_id"
            v-model="archiveOnLeave"
          />
          <RunningWorkStrip

            v-if="conversationId && !currentConversation?.archived"
            :key="conversationId"
            :conversation-id="conversationId"
            :waiting-on="currentWait?.waiting_on"
            @toggle="handleRunningWorkToggle"
          />
          <div ref="bottomSentinelRef" class="messages-bottom-sentinel" aria-hidden="true" />
        </div>
      </div>

      <div v-if="loading" class="conversation-loading-overlay">
        <div v-if="showLoadingProgressUI" class="conversation-loading">
          <div class="spinner" />
          <div class="conversation-loading-title" role="status" aria-live="polite">
            {{ loadingTitle }}
          </div>
          <div class="conversation-loading-subtitle">{{ loadingSubtitle }}</div>
          <div class="conversation-loading-bar">
            <div :class="loadingBarFillClass" :style="loadingBarFillStyle" />
          </div>
        </div>
        <div v-else class="flex items-center justify-center full-height">
          <div class="spinner" />
        </div>
      </div>

      <!-- Floating scroll-to-bottom button -->
      <div v-if="conversationId && messages.length > 0" class="chat-nav-cluster">
        <button
          v-if="showScrollToBottom"
          class="scroll-to-bottom-button"
          aria-label="Scroll to bottom"
          v-tooltip.top="scrollToBottomTooltip"
          @click="handleScrollToBottomClick"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="chat-scroll-icon">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M19 14l-7 7m0 0l-7-7m7 7V3"
            />
          </svg>
        </button>
      </div>
    </div>

    <!-- Terminal Panel -->
    <TerminalPanel
      ref="terminalPanelRef"
      :terminals="ephemeralTerminals"
      :conversation-id="conversationId"
      :model="selectedModel"
      :auto-focus-id="terminalAutoFocusId"
      :can-insert-into-input="true"
      @attached="(id, termId, closeOnExit) => onTerminalAttached?.(id, termId, closeOnExit)"
      @scope-change="(id, cid) => onTerminalScopeChange?.(id, cid)"
      @scope-error="(message) => (error = message)"
      @close="onTerminalCloseHandler"
      @insert-into-input="handleInsertFromTerminal"
      @auto-focus-consumed="terminalAutoFocusId = null"
      @active-terminal-exited="focusMessageInputIfUnfocused"
      @new-terminal="openInAppTerminal"
    />

    <ResourceNotice
      v-for="status in visibleResourceNotices"
      :key="status.kind"
      :status="status"
      @dismiss="dismissResourceNotice"
    />
    <HookHealthNotice
      v-if="hookHealth?.active && !hookHealth.dismissed"
      :status="hookHealth"
      :busy="hookHealthBusy"
      @dismiss="dismissHookHealth"
      @troubleshoot="troubleshootHook"
    />
    <IntegrationAuthNotice />

    <StatusHookRow :status="hookStatus" :stale="hookStatusStale" @action="handleStatusHookAction">
      <template #open_models="{ item }">
        <ModelPicker
          inline
          :style="{ color: item.color, backgroundColor: item.bgcolor }"
          :title="item.title || item.body"
          :trigger-label="item.body"
          :models="models"
          :selected-model="selectedModel"
          :thinking-level="statusContentProps.thinkingLevel"
          :disabled="conversationWorking || sending"
          :disabled-reason="conversationWorking ? t('modelSwitchBusy') : undefined"
          :refreshing="refreshingModels"
          :knob="knob"
          @select-model="
            conversationLive ? switchConversationModel($event) : setSelectedModel($event)
          "
          @select-combination="
            (model, level) =>
              conversationLive
                ? switchConversationCombination(model, level)
                : setSelectedCombination(model, level)
          "
          @thinking-change="
            conversationLive ? switchConversationThinkingLevel($event) : setThinkingLevel($event)
          "
          @manage-models="props.onOpenModelsModal?.()"
          @refresh-models="handleRefreshModels"
        />
      </template>
    </StatusHookRow>

    <ModelUpgradeBanner
      v-if="upgradeAllResultShown"
      :title="upgradeAllResultShown.text"
      :detail="upgradeAllResultShown.detail"
      testid="model-upgrade-all-result"
      @dismiss="upgradeAllResult = null"
    />
    <ModelUpgradeBanner
      v-else-if="upgradeAllOffer && upgradeAllPair"
      :title="`Switch your other ${upgradeAllPair.fromName} chats too?`"
      :detail="`${upgradeAllPair.fromName} → ${upgradeAllPair.toName}`"
      action="Switch all"
      testid="model-upgrade-all"
      @action="upgradeAllOthers"
      @dismiss="dismissUpgradeOffer"
    />
    <ModelUpgradeBanner
      v-else-if="modelUpgrade"
      :title="upgradeTitle"
      :detail="`${modelName(modelUpgrade.from)} → ${modelName(modelUpgrade.to)}`"
      action="Switch"
      testid="model-upgrade"
      :busy="agentWorking"
      @action="offerUpgradeAll"
      @dismiss="dismissModelUpgrade(modelUpgrade.from.id, modelUpgrade.to.id)"
    />

    <!-- Status bar -->
    <div :class="statusBarClass">
      <div class="status-bar-content">
        <ChatStatusContent v-if="showStatusContent" v-bind="statusContentProps" />
        <span :id="`${tocTargetId}-desktop`" class="status-navigation">
          <span v-if="tocPending && !statusSlotInline" class="toc-button-placeholder" />
        </span>
      </div>
    </div>

    <div v-if="bookmarkletAsking" class="bookmarklet-status" data-testid="bookmarklet-ask">
      <i class="pi pi-microphone" aria-hidden="true" />
      <span>{{ t("bookmarkletAsk").replace("{origin}", bookmarkletOrigin) }}</span>
      <Button
        size="small"
        :label="t('bookmarkletAllow')"
        :disabled="!bookmarkletAllowReady"
        @click="answerBookmarkletAsk(true)"
      />
      <Button
        size="small"
        severity="secondary"
        text
        :label="t('bookmarkletNotNow')"
        @click="answerBookmarkletAsk(false)"
      />
    </div>
    <div v-else-if="bookmarkletPage" class="bookmarklet-status" data-testid="bookmarklet-status">
      <i
        :class="['pi', bookmarkletTracing ? 'pi-circle-fill' : 'pi-bookmark']"
        aria-hidden="true"
      />
      <span>{{ t(bookmarkletStatusKey).replace("{host}", bookmarkletHost) }}</span>
    </div>
    <PvMessage
      v-if="messages.length > 0 && modelBlocked && modelAction"
      severity="warn"
      role="status"
    >
      <span>{{ noModelErrorMessage() }}</span>
      <button type="button" class="no-models-add-link" @click="actOnModelBanner">
        {{ t(modelAction) }}
      </button>
    </PvMessage>
    <!-- Message input -->
    <!-- No :key here, matching React: MessageInput must NOT remount on the
         first-message conversationId flip, or its post-await setMessage("")
         would run on a destroyed instance and the fresh instance would
         re-seed from a stale draft seed. Text sync across conversation
         switches is handled by MessageInput's draftSeed watch. -->
    <MessageInput
      ref="messageInputRef"
      v-show="!currentConversation?.archived || voicePhase !== 'idle'"
      :composer-hidden="!!currentConversation?.archived"
      :on-send="sendFromComposer"
      :voice-active="voicePhase !== 'idle'"
      :on-start-recording="prepareRecording"
      :recording-inline-available="!currentConversation?.archived"
      :on-queue="queueMessage"
      :show-queue-option="!!conversationId"
      :can-queue="canQueue"
      :disabled="sending || loading"
      :auto-focus="true"
      :injected-text="messageInputInjectedText"
      :draft-seed="draftSeed"
      :initial-rows="messageInputInitialRows"
      :conversation-id="conversationId"
      :cwd="
        !conversationId || currentConversation?.is_draft
          ? selectedCwd
          : currentConversation?.cwd || selectedCwd
      "
      :lazy-draft-id="lazyDraftId"
      :model-options="readyModels"
      :current-model-id="selectedModel"
      :default-model-id="profileDefaultModel"
      :profiles="
        agentWorking || currentConversation?.parent_conversation_id
          ? []
          : profiles.filter((profile) => !profile.project)
      "
      :is-child-conversation="!!currentConversation?.parent_conversation_id"
      :next-prompt-suggestion="nextPromptSuggestion"
      @clear-injected-text="
        diffCommentText = '';
        composerInjectedText = null;
      "
      @draft-change="handleComposerDraftChange"
      @text-change="handleTextChange"
      @draft-send-started="handleDraftSendStarted"
      @draft-cleared="handleDraftCleared"
      @recording-unsent="handleRecordingUnsent"
      @recording-unavailable="error = t('recordingUnavailable')"
      @open-terminal="openInAppTerminal"
    >
      <template #call>

        <LiveVoice
          ref="liveVoiceRef"
          :conversation-id="conversationId"
          :disabled="!!currentConversation?.archived"
          :capture-conversation="captureLiveConversation"
          :get-conversation="getLiveConversation"
          :on-return="onSelectConversation"
          @phase-change="voicePhase = $event"
        />
      </template>
      <template v-if="statusSlotInline" #status>
        <!-- An interrupted turn says so in the bar above. -->
        <ChatStatusContent v-bind="statusContentProps" :interrupted="false" />
        <span :id="`${tocTargetId}-mobile`" class="status-navigation" />
      </template>
    </MessageInput>

    <!-- Keep one TOC alive across responsive/status host changes: remounting
         would restart fragment navigation and jump to an old message link. -->
    <Teleport
      v-if="conversationId && messages.length > 0"
      defer
      :to="`#${tocTargetId}-${statusSlotInline ? 'mobile' : 'desktop'}`"
    >
      <ConversationTOC
        ref="conversationToc"
        :messages="visibleMessages"
        :outline-before="hasOlder ? messages[0]?.sequence_id : undefined"
        :view-mode="conversationViewMode"
        :container-ref="messagesContainerRef"
        :near-bottom="!showScrollToBottom"
        :conversation-id="conversationId"
        :ensure-history="ensureNavigationHistory"
        @scroll-bottom="scrollToBottom"
        @scroll-away="markUserScrolledUp"
      >
        <template #context="{ close }">
          <button
            class="overflow-menu-item"
            :disabled="conversationWorking || sending"
            :title="conversationWorking ? t('modelSwitchBusy') : 'Change model'"
            @click="openTocModelPicker(close)"
          >
            <WorkspaceActionIcon action="model" class="chat-menu-icon" />
            {{ t("model") }}
            <span class="overflow-menu-cwd">{{
              selectedModelInfo ? modelName(selectedModelInfo) : selectedModel
            }}</span>
          </button>
          <button
            v-if="!isAssistant"
            class="overflow-menu-item"
            :disabled="agentWorking"
            :title="
              agentWorking
                ? 'Cannot change directory while the agent is working'
                : 'Change working directory'
            "
            @click="
              close();
              showDirectoryPicker = true;
            "
          >
            <i class="pi pi-folder chat-menu-icon" aria-hidden="true" />
            {{ t("directory") }}
            <span
              class="overflow-menu-cwd ellipsize-start"
              :title="currentConversation?.cwd || selectedCwd"
              ><bdi>{{ tildifyPath(currentConversation?.cwd || selectedCwd) }}</bdi></span
            >
          </button>
        </template>
      </ConversationTOC>
    </Teleport>

    <div class="toc-model-picker-anchor" aria-hidden="true" inert>
      <ModelPicker
        ref="tocModelPickerRef"
        panel-class="toc-model-picker-sheet"
        :models="models"
        :selected-model="selectedModel"
        :thinking-level="statusContentProps.thinkingLevel"
        :disabled="conversationWorking || sending"
        :disabled-reason="conversationWorking ? t('modelSwitchBusy') : undefined"
        :refreshing="refreshingModels"
        :knob="knob"
        @select-model="
          conversationLive ? switchConversationModel($event) : setSelectedModel($event)
        "
        @select-combination="
          (model, level) =>
            conversationLive
              ? switchConversationCombination(model, level)
              : setSelectedCombination(model, level)
        "
        @thinking-change="
          conversationLive ? switchConversationThinkingLevel($event) : setThinkingLevel($event)
        "
        @manage-models="props.onOpenModelsModal?.()"
        @refresh-models="handleRefreshModels"
      />
    </div>

    <TagCommandModal
      v-if="tagDraft && tagDraft.id === conversationId"
      :key="tagDraft.id"
      :conversation-id="tagDraft.id"
      :initial-tags="tagDraft.tags"
      :known-tags="knownTags"
      @close="tagDraft = null"
      @saved="onTagsSaved"
    />
    <Modal :is-open="renameDraft !== null" title="Rename chat" @close="closeRename">
      <form id="slash-rename-form" class="project-form" @submit.prevent="confirmRename">
        <template v-if="renameDraft">
          <label for="slash-rename-name">Chat name</label>
          <input
            id="slash-rename-name"
            ref="renameInput"
            v-model="renameDraft.name"
            :disabled="renameSaving || renameDraft.generating"
            autocomplete="off"
            spellcheck="false"
          />
        </template>
        <p v-if="renameError" class="error-line" role="alert">{{ renameError }}</p>
      </form>
      <template #footer>
        <Button
          type="button"
          class="rename-suggest"
          :label="renameDraft?.generating ? 'Generating…' : 'Suggest a new name'"
          text
          severity="secondary"
          :loading="renameDraft?.generating"
          :disabled="renameSaving"
          @click="suggestRename"
        />
        <Button
          :label="t('cancel')"
          text
          severity="secondary"
          :disabled="renameSaving"
          @click="closeRename"
        />
        <Button
          type="submit"
          form="slash-rename-form"
          :label="t('save')"
          :loading="renameSaving"
          :disabled="renameDraft?.generating || !titleSlug(renameDraft?.name ?? '')"
        />
      </template>
    </Modal>
    <ToolsModal
      :is-open="showToolsModal"
      :tools="availableTools"
      :tool-overrides="settingsInEffect.settings.tool_overrides"
      :disable-all-tools="effectiveToolsOff"
      :disable-compaction="conversationNoTools"
      :compact-nudge-tokens="settingsInEffect.settings.compact_nudge_tokens"
      :apply-label="conversationLive ? 'Apply to this conversation' : 'Apply'"
      :on-apply="applyTools"
      :locked="conversationLive && agentWorking"
      @close="showToolsModal = false"
    />
    <ProfilesModal
      :is-open="showProfilesModal"
      :initial-profile="profileToEdit"
      :models="models"
      :tools="availableTools"
      :current="settingsInEffect.profile"
      :modified="knob.changes.length > 0"
      :on-use="useProfile"
      :on-saved="onProfileSaved"
      :locked="conversationLive && agentWorking"
      @close="showProfilesModal = false"
    />

    <!-- Directory Picker Modal -->
    <DirectoryPickerModal
      :is-open="showDirectoryPicker"
      :initial-path="currentConversation?.cwd || selectedCwd"
      :vm="pickerVM"
      @close="showDirectoryPicker = false"
      @select="applyPickedCwd"
    />

    <MessageSelectionToolbar :on-comment="handleMessageComment" />

    <!-- Git Graph Viewer -->
    <GitGraphViewer
      :cwd="reviewWorkspaceCwd"
      :checkout="reviewCheckout"
      :activity-version="messages.length"
      :machine="reviewMachine"
      :on-vm="onVm"
      :is-open="showGitGraph"
      :covered="showDiffViewer || diffDraftReviewOpen"
      :can-open-diff="true"
      :mobile-diff="isMobile"
      :selection-from="reviewSelection?.diff ?? undefined"
      :selection-to="reviewSelection?.to"
      @close="onGitGraphClose"
      @clear-selection="reviewSelection = null"
      @select-commit="(diff) => (reviewSelection = { diff, to: 'self', file: null })"
      @cwd-change="(cwd, machine) => selectReviewCheckout(cwd, machine, true)"
      @open-diff="onGitGraphOpenDiff"
    >
      <template #review>
        <DiffReviewButton :count="diffDraftNotes.length" @open="openDiffDraftReview" />
      </template>
    </GitGraphViewer>
    <ChatGraphViewer
      v-if="canOpenChatGraph"
      :key="conversationId ?? undefined"
      :conversation-id="conversationId ?? undefined"
      :is-open="showChatGraph"
      :suspended="!!chatDiff"
      @open-diff="openChatDiff"
      @jump="jumpFromChatGraph"
      @close="showChatGraph = false"
      @open-git-graph="showChatGraph = false; openWorkspaceReview('graph')"
    />

    <!-- Image annotation view. Opened by clicking any image in the
         conversation (see composables/imageComment.ts); its comments land in
         the message input like the diff viewer's. -->
    <ImageCommentModal
      v-if="imageCommentTarget"
      :key="imageCommentTarget.src"
      :target="imageCommentTarget"
      @submit="(text) => (diffCommentText = text)"
      @close="closeImageComment"
    />

    <MarkdownDocModal
      v-if="markdownDoc"
      :key="markdownDoc.url"
      :doc="markdownDoc"
      @close="closeMarkdownDoc"
    />

    <!-- Diff Viewer -->
    <component
      ref="diffViewerRef"
      :is="isMobile ? MobileDiffViewer : DiffViewer"
      :cwd="reviewCheckout ?? reviewWorkspaceCwd"
      :machine="reviewMachine"
      :on-vm="onVm"
      :is-open="showDiffViewer"
      :initial-commit="reviewSelection?.diff ?? undefined"
      :initial-file="reviewSelection?.file ?? undefined"
      :initial-to="reviewSelection?.to"
      :recording-conversation-id="
        currentConversation && !currentConversation.archived && !currentConversation.is_draft
          ? (conversationId ?? undefined)
          : undefined
      "
      :start-review-conversation="startReviewConversation"
      :follow-review-conversation="followReviewConversation"
      @close="onDiffViewerClose"
      @open-git-graph="onOpenGitGraphFromDiff"
      :review-notes="diffDraftNotes"
      :review-open="diffDraftReviewOpen"
      @save-review-comment="saveDiffDraftNote"
      @edit-review-comment="editDiffDraftNote"
      @open-review="openDiffDraftReview"
      @cwd-change="selectReviewCheckout"
    >
      <template #chat-group="{ diff, locked }">
        <nav v-if="chatDiff && !showGitGraph" class="chat-diff-nav" aria-label="Chat commits" :inert="locked">
          <button type="button" class="chat-diff-back" @click="diffViewerRef?.requestClose()">‹ Back to graph</button>
          <template v-if="chatDiff.commits.length > 1 && (diff ?? reviewSelection?.diff) === chatDiff.commits[chatDiff.index].oid">
            <button type="button" aria-label="Previous commit" :disabled="!chatDiff.index" @click="goChatDiff(chatDiff.index - 1)">‹</button>
            <select aria-label="Commit in group" :value="chatDiff.index" @change="goChatDiff(Number(($event.target as HTMLSelectElement).value))">
              <option v-for="(commit, i) of chatDiff.commits" :key="commit.oid" :value="i">
                {{ i + 1 }}/{{ chatDiff.commits.length }} · {{ commit.oid.slice(0,8) }} {{ commit.subject }}
              </option>
            </select>
            <button type="button" aria-label="Next commit" :disabled="chatDiff.index === chatDiff.commits.length - 1" @click="goChatDiff(chatDiff.index + 1)">›</button>
          </template>
        </nav>
      </template>
    </component>

    <dialog
      ref="diffDraftDialog"
      class="diff-draft-review"
      aria-labelledby="diff-draft-heading"
      @close="onDiffDraftClose"
      @click.self="dismissDiffDraftBackdrop"
    >
      <header>
        <div>
          <h2 id="diff-draft-heading">Draft review</h2>
          <small
            >{{ diffDraftNotes.length }}
            {{ diffDraftNotes.length === 1 ? "comment" : "comments" }}</small
          >
        </div>
        <button
          class="btn-text"
          type="button"
          aria-label="Close draft review"
          autofocus
          @click="diffDraftDialog?.close()"
        >
          ×
        </button>
      </header>
      <div class="diff-draft-review-notes">
        <p v-if="!diffDraftNotes.length">
          Select a line in a diff to add a comment to the chat draft.
        </p>
        <article v-for="note in diffDraftNotes" :key="note.id">
          <div class="diff-draft-review-location">
            <button class="diff-draft-file-link" type="button" @click="openDiffDraftFile(note)">
              {{ draftCommentLocation(note) }}
            </button>
            <small :title="`${note.machine}:${note.root}`"
              >{{ note.machine && note.machine !== "local" ? `${note.machine} · ` : ""
              }}{{ note.root.split("/").filter(Boolean).at(-1) || note.root }}</small
            >
          </div>
          <p>{{ note.text }}</p>
          <details v-if="note.quote || note.context" class="diff-draft-note-quote">
            <summary>{{ note.context ? "Code context" : "Quote" }}</summary>
            <pre>{{ [note.quote, note.context].filter(Boolean).join("\n\n") }}</pre>
          </details>
        </article>
      </div>
      <footer>
        <small id="diff-draft-next-step"
          >Edit your comments in the chat input before sending.</small
        >
        <button
          class="diff-viewer-btn diff-viewer-btn-primary"
          type="button"
          aria-describedby="diff-draft-next-step"
          @click="goToChatDraft"
        >
          Go to chat draft
        </button>
      </footer>
    </dialog>

    <!-- AGENTS.md Editor Modal -->
    <AgentsMdEditorModal :is-open="showAgentsMdEditor" @close="showAgentsMdEditor = false" />

    <!-- Version Checker Modal -->
    <VersionChecker
      :is-open="showVersionModal"
      :version-info="versionInfo"
      :is-loading="versionLoading"
      @close="closeVersionModal"
    />
  </div>
</template>

<script setup lang="ts">
import { provideIframeVersions } from "../composables/iframeVersions";

import ProjectHeader from "./ProjectHeader.vue";
import ActionRunsTail from "./ActionRunsTail.vue";
import { useWorkspace } from "../composables/workspace";
import { handleModifiedNavClick } from "../utils/openInNewTab";
import {
  computed,
  inject,
  nextTick,
  onMounted,
  onUnmounted,
  provide,
  reactive,
  ref,
  shallowRef,
  useId,
  watch,
} from "vue";
import Button from "primevue/button";
import PvMessage from "primevue/message";
import {
  type Message,
  type Model,
  type Conversation,
  type ChatRequest,
  type BtwExchange,
  type ToolProgress,
  type ResourceStatus,
  type HookHealthStatus,
  type Profile,
  type Settings,
  type SettingsChange,
  type ConversationSettings,
  isDistillStatusMessage,
  parseQueuedMessages,
  type GitCheckout,
  queuedMessageText,
  queuedMessageRestoreText,
  queuedTranscriptionPath,
  queuedTranscriptionTaskState,
} from "../../types";
import {
  COMPACT_IN_PLACE_REQUEST,
  COMPACT_IN_PLACE_TOOL,
  DEFAULT_COMPACT_NUDGE_TOKENS,
} from "./autoCompaction";
import {
  api,
  ApiError,
  apiJSON,
  checkoutTarget,
  modelProvidersApi,
  executableToolsApi,
  profilesApi,
} from "../../services/api";
import { btwStore } from "../../services/btwStore";
import { messageStore } from "../../services/messageStore";
import { cacheDiag } from "../../services/cacheDiag";
import {
  loadCachedDraft,
  saveCachedDraft,
  clearCachedDraft,
  rebaseCachedDraft,
  markCachedDraftPending,
  reconcileComposerDraft,
  compareStamps,
  type CachedDraft,
  type ComposerReconcileResult,
} from "../../services/draftCache";
import { automaticModelRediscovery, retryModelLookup } from "../../services/modelLookupRetry";
import { setFaviconStatus } from "../../services/favicon";
import { inputRequestKey, useConversationActivity } from "../composables/conversationActivity";
import { forgetInputDismissal, pendingRequest } from "../composables/inputDismissals";
import {
  modelAvailabilityAction,
  modelSetupHintKeys,
  modelAvailability as classifyModelAvailability,
  modelAvailabilityCopy as availabilityCopyKey,
  canSendWithModel,
  needsModel,
} from "../../utils/modelSetupHint";
import { useMarkdownMode } from "../composables/markdownMode";
import { useConversationView } from "../composables/conversationView";
import { useI18n } from "../composables/i18n";
import {
  settingsDifferences,
  reloadProfiles,
  settingsOf,
  toolOn,
  useProfiles,
  withTool,
  type SettingsKnob,
} from "../composables/profiles";
import { useDraftAutosave } from "../composables/draftAutosave";
import { useFeatureFlag } from "../composables/featureFlags";
import { useVersionChecker } from "../composables/versionChecker";
import { provideToolProgress } from "../composables/toolProgress";
import { closeImageComment, useImageCommentTarget } from "../composables/imageComment";
import { closeMarkdownDoc, useMarkdownDoc } from "../composables/markdownDoc";
import { isImeComposing } from "../../utils/imeComposing";
import { focusMessageInput, focusMessageInputIfUnfocused } from "../../utils/focusMessageInput";
import { buildMessageQuote } from "../../utils/messageQuote";
import { titleSlug } from "../../utils/conversationTitle";
import EditableTitle from "./EditableTitle.vue";
import { hasMultipleUsers } from "../../utils/messageAuthors";
import { tildifyPath } from "../../utils/tildify";
import { prettyModelName } from "../../utils/modelNames";
import { formatDay } from "../../utils/messageTime";
import {
  clearConversationViewCache,
  isHumanUserMessage,
  isVisibleConversationMessage,
  isDeliveredUserMessage,
  isFailedChatDelivery,
  isSlackPost,
  usesMessageUserTool,
} from "../../utils/conversationView";
import { SLASH_COMMANDS } from "../../utils/slashCommands";
import { replaceLocationFragment } from "../../utils/locationFragment";
import {
  btwAnchor,
  btwExchangesByAnchor,
  btwGenerationStartAnchorKey,
  focusBtwFollowUp,
  latestBtwExchange,
  scrollToBtwExchange,
} from "./btwAnchors";
import { composerDispatch } from "./composerDispatch";
import {
  perfCount,
  perfRecordConversationLoad,
  perfWrap,
  type ConversationLoadSource,
} from "../../utils/perf";
import type { OtherUsageRow, UsageEntry } from "../../utils/tokenCostGraph";
import {
  clearUsageCaches,
  usageData as buildUsageData,
  type UsageData,
} from "../../utils/usageData";
import { coalesceMessages, type CoalescedItem } from "./coalesce";
import type { RenderNode, RenderChunk, GenerationBlock } from "./renderNode";
import type { EphemeralTerminal } from "./terminalTypes";
import { INTERACTIVE_SHELL_COMMAND, isInteractiveShellLaunch } from "./terminalHelpers";
import {
  THINKING_LEVELS,
  normalizeThinkingLevelForModel,
  THINKING_LEVEL_KEY,
  storedThinkingLevel,
  type ThinkingLevel,
} from "./thinkingLevel";
import {
  SELECTED_MODEL_KEY,
  currentModelId,
  pickReadyModel,
  pickInitialModel,
  serverDefaultModel,
  storedSelectedModel,
} from "./selectedModel";
import { RefusalContinueKey } from "./refusalContinue";

import MessageInput from "./MessageInput.vue";
import {
  answerBookmarkletAsk,
  bookmarkletAllowReady,
  bookmarkletAsking,
  bookmarkletInserts,
  bookmarkletLinked,
  bookmarkletOrigin,
  bookmarkletPage,
  bookmarkletTracing,
} from "../composables/bookmarklet";
import RunningWorkStrip from "./RunningWorkStrip.vue";
import ArchiveFinishedChat from "./ArchiveFinishedChat.vue";
import { BackgroundJobsKey, useBackgroundJobs } from "../composables/backgroundJobs";
import { ConversationsListKey } from "../composables/subagentLive";
import type { RecordingMode, RecordingPreparation } from "./recordingDestination";
import ConversationTOC from "./ConversationTOC.vue";
import ModelBar from "./ModelBar.vue";
import ModelPicker from "./ModelPicker.vue";
import WorkspaceActionIcon from "./WorkspaceActionIcon.vue";
import SystemPromptView from "./SystemPromptView.vue";
import DirectoryPickerModal from "./DirectoryPickerModal.vue";
import Modal from "./Modal.vue";
import TagCommandModal from "./TagCommandModal.vue";
import { parseTags } from "./conversationDrawerShared";
import { parseTagCommand } from "../../utils/tagCommand";
import { offeredTags } from "../../utils/tagFilter";
import ProfilesModal from "./ProfilesModal.vue";
import ToolsModal from "./ToolsModal.vue";
import MessageSelectionToolbar from "./MessageSelectionToolbar.vue";
import DiffViewer from "./DiffViewer.vue";
import MobileDiffViewer from "./MobileDiffViewer.vue";
import type { ReviewConversationStart } from "./useReviewRecording";
import ImageCommentModal from "./ImageCommentModal.vue";
import MarkdownDocModal from "./MarkdownDocModal.vue";
import GitGraphViewer from "./GitGraphViewer.vue";
import ChatGraphViewer from "./ChatGraphViewer.vue";
import type { GraphLabel, GraphSource } from "./chatGraphLanes";
import DiffReviewButton from "./DiffReviewButton.vue";
import "./draftDiffReview.css";
import {
  type DraftDiffComment,
  type NewDraftDiffComment,
  draftCommentLocation,
  editDraftDiffComment,
  formatDraftDiffComment,
  hasDraftDiffComments,
  readDraftDiffComments,
} from "./draftDiffReview";
import AgentsMdEditorModal from "./AgentsMdEditorModal.vue";
import TerminalPanel from "./TerminalPanel.vue";
import VersionChecker from "./VersionChecker.vue";
import ChatOverflowMenu from "./ChatOverflowMenu.vue";
import LiveVoice from "./LiveVoice.vue";
import LiveExchange from "./LiveExchange.vue";
import type { LiveCallDestination } from "../composables/liveCallConversation";
import {
  hasOpenDialog,
  isInsideTerminal,
  matchChatInterfaceAction,
  terminalOwnsKey,
} from "../../utils/menuShortcuts";
import ChunkHost from "./ChunkHost.vue";
import { chunkMountKey } from "./chunkMount";
import { collectReactions, messageUserContextKey, targetResolver } from "./messageUserContext";
import { chatGitWorkspaceKey } from "./chatGitWorkspace";
import { slackDirectoryKey } from "./slackDirectory";
import { sameSlackDirectory, slackDirectory } from "../../utils/slack";
import { storedSelectedCwd, storeSelectedCwd } from "../../utils/selectedCwd";
import QueuedGhostMessage from "./QueuedGhostMessage.vue";
import { hiddenInBrief, queueMenuActions, useVisibleQueuedMessages } from "../composables/visibleQueuedMessages";
import { useStatusBar } from "../composables/statusBar";
import TranscriptionTask from "./TranscriptionTask.vue";
import ChatStatusContent from "./ChatStatusContent.vue";
import StatusHookRow from "./StatusHookRow.vue";
import type { MachineTarget, StatusBarItem } from "../../services/api";
import MarkdownContent from "./MarkdownContent.vue";
import InlineText from "./InlineText.vue";
import ThinkingContent from "./tools/ThinkingContent.vue";
import ResourceNotice from "./ResourceNotice.vue";
import HookHealthNotice from "./HookHealthNotice.vue";
import IntegrationAuthNotice from "./IntegrationAuthNotice.vue";
import ModelUpgradeBanner from "./ModelUpgradeBanner.vue";

// Props mirror ChatInterfaceProps in the React source. Callbacks that
// ChatInterface awaits or simply invokes are passed as function props
// (matching MessageInput.vue's onSend pattern) so the await semantics survive.
const props = withDefaults(
  defineProps<{
    conversationId: string | null;
    streamStatus?: "connected" | "reconnecting" | "disconnected";
    reconnectNonce?: number;
    resourceStatuses?: ResourceStatus[];
    onResourceStatus?: (status: ResourceStatus) => void;
    hookHealth?: HookHealthStatus | null;
    onHookHealth?: (status: HookHealthStatus) => void;
    onTroubleshootHook?: (status: HookHealthStatus) => Promise<void>;
    onOpenDrawer: () => void;
    onNewConversation: () => Promise<boolean>;
    isAssistant?: boolean;
    onSelectConversation?: (conversation: Conversation) => void;
    onArchiveConversation?: (conversationId: string, finishedSeq?: number) => Promise<void>;

    /** Marks the conversation unread; absent when it can't be (it is unread). */
    onMarkUnread?: () => void;
    currentConversation?: Conversation;
    conversations: Conversation[];
    onConversationUpdate?: (conversation: Conversation) => void;
    onMessageSent?: (conversationId: string) => void;
    onFirstMessage?: (
      message: string,
      model: string,
      cwd?: string,
      conversationOptions?: ChatRequest["conversation_options"],
      skills?: string[],
      keepFoundSecrets?: boolean,
    ) => Promise<void>;
    mostRecentCwd?: string | null;
    isDrawerCollapsed?: boolean;
    onToggleDrawerCollapse?: () => void;
    openDiffViewerTrigger?: number;
    openGitGraphTrigger?: number;
    openTerminalTrigger?: number;
    modelsRefreshTrigger?: number;
    cwdSyncTrigger?: number;
    onOpenModelsModal?: (mode?: "manage" | "add") => void;
    onOpenMcpServersModal?: () => void;

    onOpenFileFinder?: () => void;
    onOpenCommandPalette?: () => void;
    ephemeralTerminals: EphemeralTerminal[];
    setEphemeralTerminals: (
      next: EphemeralTerminal[] | ((prev: EphemeralTerminal[]) => EphemeralTerminal[]),
    ) => void;
    onTerminalAttached?: (id: string, termId: string | null, closeOnExit: boolean) => void;
    onTerminalScopeChange?: (id: string, conversationId: string | null) => void;
    onTerminalClose?: (id: string) => void;
    navigateUserMessageTrigger?: number;
    /** Incremented when app navigation explicitly selects a conversation. */
    scrollToBottomTrigger?: number;
    questionTarget?: { id: string; sequence: number };
    onConversationUnarchived?: (conversation: Conversation) => void;
    onDraftCreated?: (conversation: Conversation) => void;
    /** The composer text of a new conversation or draft changed. */
    onComposerInput?: (text: string, cwd: string | null) => void;
    /** A new conversation or draft is being sent; the result undoes that if
     *  the send fails. */
    onComposerSubmit?: (text: string, cwd: string | null) => () => void;
    /** A request creating a new conversation's draft went out; the result
     *  marks it settled. */
    onComposerCreate?: () => () => void;
    /** Comment block from the standalone file editor (App-level modal) to
     *  inject into the message input. Fresh object per submit. */
    externalCommentText?: { text: string } | null;
  }>(),
  {
    streamStatus: "connected",
    reconnectNonce: 0,
  },
);
const workspace = useWorkspace();
// The conversation works on a VM: its cwd, and the diff viewer, git graph and
// terminal, are there.
const onVm = computed(() => !!workspace.vmFor(props.conversationId));
// The directory picker browses the conversation's VM, if it has one.
const pickerVM = computed(() => {
  const vm = workspace.vmFor(props.conversationId);
  return vm && props.conversationId
    ? { conversationId: props.conversationId, name: vm.vm_name }
    : undefined;
});

const { t } = useI18n();
const conversations = inject(ConversationsListKey);
if (!conversations) throw new Error("ChatInterface requires ConversationsListKey");
const backgroundJobCount = computed(
  () =>
    conversations.value.find((c) => c.conversation_id === props.conversationId)
      ?.running_background_jobs ?? 0,
);
provide(
  BackgroundJobsKey,
  useBackgroundJobs(
    computed(() => props.conversationId),
    backgroundJobCount,
  ),
);
const { markdownMode } = useMarkdownMode();
// The open conversation's options: its settings (as of the last change) and
// the profile they came from.
const conversationOptions = computed<
  Partial<Settings> & {
    profile?: string;
    subagent_profile?: string;
    disable_all_tools?: boolean;
    disable_compact_nudges?: boolean;
    kind?: string;
  }
>(() => {
  try {
    return JSON.parse(props.currentConversation?.conversation_options || "{}") ?? {};
  } catch {
    return {};
  }
});
const conversationToolOverrides = computed<Record<string, string>>(
  () => conversationOptions.value.tool_overrides ?? {},
);
// With the message_user tool on, the agent chats through it, and the view has
// its own (brief) default.
const messageUserEnabled = computed(() =>
  usesMessageUserTool(props.currentConversation?.conversation_options),
);
const { conversationViewMode, toggleConversationViewMode } =
  useConversationView(messageUserEnabled);
// A view-mode switch refilters coalescedItems, which renumbers every chunk
// and can restructure them wholesale; reset the tail-first floor and
// re-prime for the new model. Synchronous on purpose: renderModel is a
// pull-based computed, so primeTailFirstMount reads the NEW model here, and
// the floor is in place before the next DOM flush — toggling back to "all"
// in a huge conversation must not synchronously mount 20k rows. (Functions
// hoisted; safe to reference at setup time.)
watch(conversationViewMode, () => {
  resetTailFirst();
  // Band keys are positions in the view's items: another view's bands reuse
  // them.
  expandedCarriedBands.clear();
  primeTailFirstMount();
});
const {
  hasUpdate,
  versionInfo,
  showModal: showVersionModal,
  isLoading: versionLoading,
  openModal: openVersionModal,
  closeModal: closeVersionModal,
} = useVersionChecker();

// ---- core state ----
const tocModelPickerRef = ref<InstanceType<typeof ModelPicker> | null>(null);
async function openTocModelPicker(close: (instant?: boolean) => Promise<void>) {
  await close(true);
  tocModelPickerRef.value?.open();
}
const messageInputRef = ref<InstanceType<typeof MessageInput> | null>(null);
const liveVoiceRef = ref<InstanceType<typeof LiveVoice> | null>(null);
const voicePhase = ref<"idle" | "connecting" | "live">("idle");
const liveExchangeTurns = computed(() => {
  const live = liveVoiceRef.value;
  return voicePhase.value !== "idle" && live ? live.transcript : [];
});
const liveExchangeOriginTitle = computed(() => {
  const live = liveVoiceRef.value;
  return live && live.transcriptConversationId !== props.conversationId
    ? live.transcriptTitle
    : undefined;
});
const headerCallLabel = computed(() =>
  voicePhase.value === "idle"
    ? t("startVoiceConversation")
    : voicePhase.value === "connecting"
      ? "Cancel voice call"
      : "End voice call",
);
function startVoice() {
  void liveVoiceRef.value?.start();
}
function onHeaderCallClick() {
  if (voicePhase.value === "idle") startVoice();
  else liveVoiceRef.value?.stop();
}
// Call through synchronously: screen capture must retain the user gesture.
defineExpose({
  editProfiles,
  canRecordAudio: computed(() => messageInputRef.value?.canRecordAudio ?? false),
  canRecordScreen: computed(() => messageInputRef.value?.canRecordScreen ?? false),
  beginRecording: (mode: RecordingMode) => messageInputRef.value?.beginRecording(mode),
});

// Shallow: rows are immutable and the list is only ever replaced whole. Deep
// proxies made every computed walking a large conversation track each field
// it read, which dominated opening one.
const messages = shallowRef<Message[]>([]);

const hasOlder = ref(false);
const chatGitWorkspace = shallowRef<{ path: string; machine: string } | null>(null);
provide(chatGitWorkspaceKey, chatGitWorkspace);
const hasGitInfo = computed(() => hasOlder.value || messages.value.some((message) => message.type === "gitinfo"));
watch(
  [
    () => props.conversationId,
    () => props.currentConversation?.cwd,
    () => workspace.vmFor(props.conversationId)?.vm_name,
    hasGitInfo,
  ],
  async ([conversationId, cwd, vmName, hasInfo], _, onCleanup) => {
    chatGitWorkspace.value = null;
    if (!conversationId || !cwd || !hasInfo) return;
    let stale = false;
    onCleanup(() => {
      stale = true;
    });
    const machine = vmName ?? "";
    try {
      const { workspace: path } = await api.getRecentCheckouts(cwd, {
        conversationId,
        expectedMachine: machine,
      });
      if (!stale && path) chatGitWorkspace.value = { path, machine };
    } catch (err) {
      console.error("Failed to resolve chat workspace:", err);
    }
  },
  { immediate: true },
);
// The TOC button shows once an opened conversation's messages are in; until
// then a placeholder holds its place, so the readout beside it (the model
// picker, whose panel may be open) doesn't shift when it shows. A saved
// draft has no messages to wait for.
const tocPending = computed(
  () =>
    !!props.conversationId && !props.currentConversation?.is_draft && messages.value.length === 0,
);
const btwExchanges = ref<BtwExchange[]>([]);

// The id of the bottom-most message in the conversation. Provided to
// descendant Message components (through the recursive MessageRenderNode) so
// an error message can show its Retry button only when it is last: once a
// retry (or any new turn) appends a message, the error is no longer at the
// bottom and retrying it would be a server-side no-op.
//
// Slug markers and rename notices don't count. They land after the turn, at
// an arbitrary point (naming races the first turn), so treating one as "last"
// would hide the Retry button on a genuinely retryable error. The server's
// GetLatestActionableMessage skips them for the same reason.
const lastMessageId = computed(() => {
  for (let i = messages.value.length - 1; i >= 0; i--) {
    if (!["slug", "rename", "livetranscript"].includes(messages.value[i].type)) {
      return messages.value[i].message_id;
    }
  }
  return null;
});
provide("lastMessageId", lastMessageId);

// The server suggests what the user will type after a turn. It stands only
// while nothing has happened since that turn ended, besides usage markers
// and git and model notes (a new generation, for one, ends it), and nothing
// the user sent waits in the queue. On by default, like the server, so the
// chip neither waits on nor depends on the flags fetch.
const nextPromptSuggestionsOn = useFeatureFlag("next-prompt-suggestions", true);
const nextPromptSuggestion = computed(() => {
  const conv = props.currentConversation;
  if (
    !nextPromptSuggestionsOn.value ||
    !conv?.next_prompt_suggestion ||
    currentActivity.value ||
    loading.value ||
    queuedGhosts.value.length
  ) {
    return null;
  }
  const seq = conv.next_prompt_suggestion_seq;
  for (let i = messages.value.length - 1; i >= 0 && messages.value[i].sequence_id > seq; i--) {
    if (!["slug", "gitinfo", "modelchange", "rename"].includes(messages.value[i].type)) return null;
  }
  return conv.next_prompt_suggestion;
});

// When more than one distinct human user (by exe.dev email) has participated in
// a conversation, descendant Message components show each user message's author
// email. Empty-string emails are ignored (unauthenticated/direct access), so a
// mix of empty and a single real email still counts as one participant and
// elides the label. Provided to Message.vue through MessageRenderNode.
const showUserEmails = computed(() => {
  perfCount("chat.showUserEmails");
  return hasMultipleUsers(messages.value);
});
provide("showUserEmails", showUserEmails);
// Only the workspace Assistant receives texted messages.
provide(
  "isAssistantConversation",
  computed(() => !!props.isAssistant),
);
const loading = ref(true);
// Run the status-bar hook once the conversation has loaded and after every
// message. Not for drafts or archived conversations.
const { status: hookStatus, stale: hookStatusStale } = useStatusBar(
  () =>
    props.currentConversation?.is_draft || props.currentConversation?.archived
      ? null
      : props.conversationId,
  () => !loading.value,
  [() => messages.value.at(-1)?.sequence_id, () => props.currentConversation?.model],
);
function handleStatusHookAction(item: StatusBarItem) {
  switch (item.action) {
    case "open_files":
      props.onOpenFileFinder?.();
      break;
    case "open_mcp":
      props.onOpenMcpServersModal?.();
      break;
    case "open_commands":
      props.onOpenCommandPalette?.();
      break;
    case "open_diff":
      if (item.args?.commit) handleOpenDiffViewer(item.args.commit);
      else openWorkspaceReview("diff");
      break;
    case "open_terminal":
      focusOrOpenTerminal();
      break;
    case "open_git":
      openChatGraph();
      break;
    case "open_directory":
      showDirectoryPicker.value = true;
      break;
  }
}
const renderingConversation = ref(false);
const showLoadingProgressUI = ref(false);
const loadingProgress = ref<{
  phase: "cache" | "downloading" | "parsing" | "rendering";
  bytesDownloaded: number;
  bytesTotal?: number;
  messages?: number;
  source?: ConversationLoadSource;
} | null>(null);
const sending = ref(false);
const error = ref<string | null>(null);

const visibleResourceNotices = computed(() =>
  (props.resourceStatuses ?? []).filter((status) => status.active && !status.dismissed),
);

async function dismissResourceNotice(status: ResourceStatus) {
  try {
    props.onResourceStatus?.(await api.dismissResourceNotice(status.kind, status.episode_id));
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e);
  }
}
const hookHealthBusy = ref(false);
async function dismissHookHealth(status: HookHealthStatus) {
  hookHealthBusy.value = true;
  try {
    props.onHookHealth?.(await api.dismissHookHealth(status.episode_id));
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e);
  } finally {
    hookHealthBusy.value = false;
  }
}

async function troubleshootHook(status: HookHealthStatus) {
  hookHealthBusy.value = true;
  try {
    await props.onTroubleshootHook?.(status);
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e);
  } finally {
    hookHealthBusy.value = false;
  }
}
const models = ref<Model[]>(window.__SHELLEY_INIT__?.models || []);
const providerIds = ref<string[] | undefined>(undefined);
const modelLookup = ref<"loading" | "ok" | "failed">(
  window.__SHELLEY_INIT__?.models ? "ok" : "loading",
);
const providerLookup = ref<"loading" | "ok" | "failed">("loading");
const discoveryIncomplete = ref(!!window.__SHELLEY_INIT__?.model_discovery_incomplete);
let modelRequest = 0;
let providerRequest = 0;
const modelBlocked = ref(false);
const modelAvailability = computed(() =>
  classifyModelAvailability({
    selected: selectedModel.value,
    readyIds: readyModelIds.value,
    providerIds: providerIds.value,
    modelLookup: modelLookup.value,
    providerLookup: providerLookup.value,
    incomplete: discoveryIncomplete.value,
    modelCount: models.value.length,
  }),
);
const modelAvailabilityCopy = computed(() =>
  availabilityCopyKey(modelAvailability.value, selectedModel.value),
);

// Ready model ids, surfaced to MessageInput for /model argument autocomplete.
const readyModelIds = computed(() => models.value.filter((m) => m.ready).map((m) => m.id));
// Ready models with reasoning capabilities, for the same autocomplete to offer
// only levels the target model accepts.
const readyModels = computed(() => models.value.filter((m) => m.ready));
const profileDefaultModel = computed(() => serverDefaultModel() || pickReadyModel(models.value));

const modelAction = computed(() => modelAvailabilityAction(modelAvailability.value));
function actOnModelBanner() {
  switch (modelAction.value) {
    case "addModel":
      return props.onOpenModelsModal?.(
        modelSetupHintKeys(
          window.__SHELLEY_INIT__?.model_setup_hint,
          window.__SHELLEY_INIT__?.is_exe_dev,
        ).actions.length
          ? "manage"
          : "add",
      );
    case "bannerSettings":
      return props.onOpenModelsModal?.("manage");
    case "bannerChoose":
      return tocModelPickerRef.value?.open();
    case "bannerRefresh":
      return handleRefreshModels();
  }
}

function noModelErrorMessage(): string {
  if (
    modelAvailability.value === "choose" &&
    selectedModel.value &&
    !selectedModel.value.startsWith("provider:")
  ) {
    return t("modelUnavailable").replace("{model}", selectedModel.value);
  }
  return t(modelAvailabilityCopy.value);
}

const thinkingLevel = ref<ThinkingLevel>(storedThinkingLevel());
function setThinkingLevel(level: ThinkingLevel) {
  thinkingLevel.value = level;
  localStorage.setItem(THINKING_LEVEL_KEY, level);
}

function thinkingLevelForModel(modelId: string, level: ThinkingLevel): ThinkingLevel {
  const model = models.value.find((candidate) => candidate.id === modelId);
  return normalizeThinkingLevelForModel(level, model);
}

// selectedModel is "" when the server serves no models. Deliberately no
// hardcoded fallback id: inventing one (this used to default to
// "claude-sonnet-4.6") made the composer look usable and turned a clear
// "no models configured" state into a misleading "Unsupported model:
// claude-sonnet-4.6" error from the server. Empty disables sending instead.
const initialPreferredModel = storedSelectedModel();
const selectedModel = ref<string>(
  pickInitialModel(models.value, initialPreferredModel, discoveryIncomplete.value),
);
provide(RefusalContinueKey, { models, selectedModel, thinkingLevel });
// applyModel updates the picker's local state only (ref + localStorage).
// Used both by user picks and by server echoes; never talks to the server.
function applyModel(model: string) {
  selectedModel.value = model;
  localStorage.setItem(SELECTED_MODEL_KEY, model);
  if (error.value === t("providerSelectionRequired")) error.value = null;
}
// In-flight picker PUT tracking. While a PUT for a draft is outstanding,
// the conversation-model watch ignores echoes FOR THAT DRAFT: they are
// either our own PUT reflecting back or a stale row racing a newer pick,
// and applying them would visibly revert the picker the user just moved.
// Echoes for other conversations (a genuine switch) still apply. Once the
// last PUT settles, echoes flow again and converge on the server's value.
let modelPutsInFlight = 0;
let modelPutDraftId: string | null = null;
// putDraftModel best-effort syncs a picked model onto the server-side
// draft row. A 404 means the draft was promoted concurrently (the model
// then travels with the promoting chat POST); other failures fall back to
// the same promote-time sync.
function putDraftModel(draftId: string, model: string) {
  modelPutsInFlight++;
  modelPutDraftId = draftId;
  api
    .updateDraft(draftId, { model })
    .catch(() => {})
    .finally(() => {
      modelPutsInFlight--;
      if (modelPutsInFlight === 0) modelPutDraftId = null;
    });
}
// Changing the settings of a conversation that is already under way: they are
// server state, baked into the agent loop. The server validates, rebuilds the
// loop, records a marker in the log, and broadcasts the updated conversation,
// which the currentConversation watches apply — so nothing is applied locally
// first, and a rejected change doesn't visibly snap back.
async function updateConversationSettings(change: SettingsChange) {
  const id = props.conversationId;
  if (!id) return;
  await api.updateConversationSettings(id, change);
}
// The picker's changes go to the server one at a time, in the order made. A
// change can be worked out when its turn comes, from the settings the one
// before left, which the picker may not show yet; null changes nothing.
type QueuedChange = SettingsChange | ((s: Settings) => SettingsChange | null);
let settingsQueue = Promise.resolve<{ id: string; settings: ConversationSettings } | null>(null);
let settingsQueued = 0;
// Resolves true once this change is accepted by the server.
function changeConversationSettings(change: QueuedChange): Promise<boolean> {
  const id = props.conversationId;
  if (!id) return Promise.resolve(false);
  let accepted = false;
  settingsQueued++;
  settingsQueue = settingsQueue.then(async (prior) => {
    let left = prior?.id === id ? prior : null;
    try {
      // A change made just before switching conversations is dropped.
      const c =
        typeof change !== "function"
          ? change
          : props.conversationId === id
            ? change(left?.settings ?? settingsInEffect.value.settings)
            : null;
      if (c) {
        left = { id, settings: await api.updateConversationSettings(id, c) };
        accepted = true;
      }
    } catch (err) {
      error.value = err instanceof Error ? err.message : "Failed to change settings";
      left = null;
    }
    // Once the queue empties, the conversation shows what's in effect.
    return --settingsQueued ? left : null;
  });
  return settingsQueue.then(() => accepted);
}

// The open conversation's reasoning level, as the pills name it.
function conversationLevel(): ThinkingLevel {
  return (settingsInEffect.value.settings.thinking_level || "default") as ThinkingLevel;
}

// Prefer a name the user set; otherwise prettify, so long ids like
// "deepseek-v4.1-flash-1017-fireworks" read as "DeepSeek V4.1 Flash 1017".
function modelName(m: Model): string {
  return m.display_name && m.display_name !== m.id ? m.display_name : prettyModelName(m.id);
}

const upgradeTitle = computed(() => {
  const u = modelUpgrade.value?.from.upgrade;
  return u?.kind === "generation"
    ? `New ${u.line} generation available`
    : `Newer version of ${u?.line} available`;
});

const modelUpgrade = computed(() => {
  if (
    loading.value ||
    props.currentConversation?.archived ||
    props.currentConversation?.parent_conversation_id
  ) {
    return null;
  }
  const from = models.value.find((m) => m.id === settingsInEffect.value.settings.model);
  const to = models.value.find((m) => m.id === from?.upgrade?.to);
  if (!from || !to) return null;
  return { from, to };
});


// The switch just made, to repeat on other chats. Held in a ref because the
// upgrade itself is gone once the switch lands.
const upgradeAllPair = ref<{
  conversationId: string;
  from: string;
  to: string;
  fromName: string;
  toName: string;
} | null>(null);
// What the offer did, shown in the chat it was taken from.
const upgradeAllResult = ref<{ conversationId: string; text: string; detail?: string } | null>(
  null,
);
const upgradeAllResultShown = computed(() =>
  upgradeAllResult.value?.conversationId === props.conversationId ? upgradeAllResult.value : null,
);
// Offered once per destination, in the chat just switched once the server accepted it,
// and only when some other chat is still on the old model.
const upgradeAllOffer = computed(() => {
  const pair = upgradeAllPair.value;
  return (
    !!pair &&
    !models.value.find((m) => m.id === pair.to)?.upgrade_prompt_done &&
    pair.conversationId === props.conversationId &&
    conversations.value.some(
      (c) => c.model === pair.from && c.conversation_id !== props.conversationId && !c.archived,
    )
  );
});

async function offerUpgradeAll() {
  const upgrade = modelUpgrade.value!;
  if (!conversationLive.value) {
    setSelectedModel(upgrade.to.id);
    return;
  }
  const conversationId = props.conversationId!;
  if (!(await switchConversationModel(upgrade.to.id))) return;
  upgradeAllPair.value = {
    conversationId,
    from: upgrade.from.id,
    to: upgrade.to.id,
    fromName: modelName(upgrade.from),
    toName: modelName(upgrade.to),
  };
}

async function upgradeAllOthers() {
  const { conversationId, from, to, fromName, toName } = upgradeAllPair.value!;
  try {
    const { upgraded: n, skipped } = await api.upgradeAllModels(from, to);
    markUpgradeAnswered(to);
    const chats = (k: number) => `${k} ${k === 1 ? "chat" : "chats"}`;
    upgradeAllResult.value = {
      conversationId,
      text: n
        ? `✓ Switched ${chats(n)} from ${fromName} to ${toName}`
        : `No other ${fromName} chats switched`,
      // Switching would stop their turn, so they keep the old model.
      detail: skipped ? `Skipped ${chats(skipped)} still running` : undefined,
    };
  } catch (err) {
    error.value = err instanceof Error ? err.message : "Failed to upgrade other conversations";
  }
}

function markUpgradeAnswered(to: string) {
  const model = models.value.find((m) => m.id === to);
  if (model) model.upgrade_prompt_done = true;
  if (upgradeAllPair.value?.to === to) upgradeAllPair.value = null;
}

async function dismissUpgradeOffer() {
  const { to } = upgradeAllPair.value!;
  try {
    await api.dismissUpgradePrompt(to);
    markUpgradeAnswered(to);
  } catch (err) {
    error.value = err instanceof Error ? err.message : "Failed to record the answer";
  }
}

async function dismissModelUpgrade(from: string, to: string) {
  try {
    await api.dismissModelUpgrade(from, to);
    await reloadModels();
  } catch (err) {
    error.value = err instanceof Error ? err.message : "Failed to dismiss upgrade";
  }
}

function switchConversationModel(model: string): Promise<boolean> {
  if (model === settingsInEffect.value.settings.model) return Promise.resolve(false);
  // The server rounds the reasoning level to one the model has.
  return changeConversationSettings({ model });
}

function switchConversationCombination(
  model: string,
  level: Exclude<ThinkingLevel, "default"> | null,
) {
  if (level === null) {
    return switchConversationModel(model);
  }
  if (model === settingsInEffect.value.settings.model && level === conversationLevel()) return;
  changeConversationSettings({ model, thinking_level: level });
}

// Reasoning pills in the status readout's picker. Same policy as the model
// above: the server's echo drives the pill.
function switchConversationThinkingLevel(level: ThinkingLevel) {
  // The pills are radios and re-emit on a click on the current one; without this
  // guard that rebuilds the agent loop and appends a marker for a no-op.
  if (level === conversationLevel()) return;
  changeConversationSettings({ thinking_level: level === "default" ? "" : level });
}

// Model pick from the composer's picker (new/draft conversations), where the
// model is still purely client state until the first send.
//
// setSelectedModel is the USER-pick path. Server-driven updates (conversation
// switch, /model echo) go through applyModel instead — that split, not a
// value-equality guard, is what keeps echoes from looping back into PUTs: an
// equality check against the (stale until the echo lands) conversation row
// would drop a legitimate re-pick of the original model made while a previous
// pick's PUT was still in flight.
function setSelectedModel(model: string) {
  const rounded = thinkingLevelForModel(model, thinkingLevel.value);
  if (rounded !== thinkingLevel.value) setThinkingLevel(rounded);
  applyModel(model);
  // Keep the server-side draft row in sync with the picker. Without this,
  // the draft keeps the model it was created with until the promoting chat
  // POST overrides it — so a client that promotes without an explicit
  // `model` (push reply, crashed client's retry) or another device
  // reopening the draft sees the stale model.
  const draftId =
    props.currentConversation?.is_draft && props.conversationId
      ? props.conversationId
      : lazyDraftId.value;
  if (draftId) putDraftModel(draftId, model);
}

function setSelectedCombination(model: string, level: Exclude<ThinkingLevel, "default"> | null) {
  if (level !== null) setThinkingLevel(level);
  setSelectedModel(model);
}

const selectedCwd = ref<string>("");
const cwdInitialized = ref(false);
// A reopened draft owns its cwd, even when this browser last used another
// directory. Seed the local picker state so completion and promotion agree.
// Watching only these fields leaves an optimistic pick intact while its
// persistence request is in flight (unrelated draft echoes must not reset it).
watch(
  [
    () => props.conversationId,
    () => props.currentConversation?.is_draft,
    () => props.currentConversation?.cwd,
  ],
  ([id, isDraft, cwd]) => {
    if (id && isDraft && cwd) {
      selectedCwd.value = cwd;
      cwdInitialized.value = true;
    }
  },
  { immediate: true },
);
function setSelectedCwd(cwd: string) {
  selectedCwd.value = cwd;
  storeSelectedCwd(cwd);
}

const cwdError = ref<string | null>(null);
const showDirectoryPicker = ref(false);

// Directory pick from the picker modal. How it applies depends on whether the
// conversation exists yet — the same split as the model picker: a draft's cwd is
// client state until the first send, while an existing conversation's is server
// state (the agent's tools run there), so it has to change through the server so
// the live toolset moves with it and the agent is told where it now is.
async function applyPickedCwd(path: string) {
  cwdError.value = null;
  const id = props.conversationId;
  if (!id || props.currentConversation?.is_draft) {
    setSelectedCwd(path);
    // Drafts keep their cwd in the row as well as locally, so a reload or
    // another device sees the pick (and so re-opening this picker starts from
    // it — it reads currentConversation?.cwd first). 404 once promoted, which
    // is a no-op: the cwd travels with the send by then. Mirrors
    // setConversationCwd in App.vue, the command-palette path to the same
    // change.
    if (id) {
      api.updateDraft(id, { cwd: path }).catch((err) => {
        console.debug("Could not persist draft cwd (likely already promoted):", err);
      });
    }
    return;
  }
  try {
    await api.setConversationCwd(id, path);
    // Deliberately no local write: the server broadcasts the updated
    // conversation and the currentConversation watch applies it, so a rejected
    // change can't leave the readout claiming a directory we are not in.
  } catch (err) {
    console.error("Failed to change directory:", err);
    error.value = err instanceof Error ? err.message : "Failed to change directory";
  }
}
const isMobile = ref(window.innerWidth < 768);
const showDiffViewer = ref(false);
type DiffViewerSelection = { diff: string | null; to: string; file: string | null };
const diffViewerRef = ref<{
  requestClose: () => void;
  getSelection: () => DiffViewerSelection & { checkout: GitCheckout | null };
} | null>(null);
const reviewSelection = ref<DiffViewerSelection | null>(null);
const showGitGraph = ref(false);
const showChatGraph = ref(false);
const chatSpecificGraphsEnabled = useFeatureFlag("chat-specific-graphs");
const canOpenChatGraph = computed(() => chatSpecificGraphsEnabled.value && !!props.conversationId);
const chatDiff = ref<{ root: string; commits: GraphLabel[]; index: number } | null>(null);
function openChatDiff(root: string, commits: GraphLabel[], index: number) {
  beginReview("", root);
  chatDiff.value = { root, commits, index };
  goChatDiff(index);
  window.history.pushState({ chatDiff: true }, "");
}
// The browser's back button closes the diff, so closing it any other way has
// to drop the entry openChatDiff added.
let droppingChatDiffEntry = false;
watch(chatDiff, (now) => {
  if (now || !window.history.state?.chatDiff) return;
  droppingChatDiffEntry = true;
  window.history.back();
});
function onChatDiffBack(event: PopStateEvent) {
  if (!droppingChatDiffEntry && !chatDiff.value) return;
  event.stopImmediatePropagation();
  droppingChatDiffEntry = false;
  if (!chatDiff.value) return;
  if (showDiffViewer.value) {
    diffViewerRef.value?.requestClose();
    if (showDiffViewer.value) {
      // Recording prevented the close. Restore the consumed Back entry.
      window.history.pushState({ chatDiff: true }, "");
      return;
    }
  }
  if (showGitGraph.value) {
    returnToDiffFromGraph.value = false;
    onGitGraphClose();
  }
}
onMounted(() => window.addEventListener("popstate", onChatDiffBack, true));
onUnmounted(() => window.removeEventListener("popstate", onChatDiffBack, true));
function goChatDiff(index: number) {
  const group = chatDiff.value;
  if (!group) return;
  group.index = index;
  onGitGraphOpenDiff(group.commits[index].oid, { gitRoot: group.root, machine: "" });
}
const returnToDiffFromGraph = ref(false);
const showAgentsMdEditor = ref(false);
const reviewCheckout = ref<string | undefined>(undefined);
const reviewWorkspaceCwd = ref("");
const reviewMachine = ref<MachineTarget>({});
const diffCommentText = ref("");
const composerWithDiffComments = shallowRef("");
const diffDraftNotes = computed(() =>
  showDiffViewer.value || showGitGraph.value || diffDraftReviewOpen.value
    ? readDraftDiffComments(composerWithDiffComments.value)
    : [],
);
const diffDraftDialog = ref<HTMLDialogElement | null>(null);
const diffDraftReviewOpen = ref(false);

// The image being annotated, if any (module state so any image in the message
// tree can open the view without prop drilling).
const imageCommentTarget = useImageCommentTarget();
const markdownDoc = useMarkdownDoc();
const agentWorking = ref(false);
const activity = useConversationActivity(() => conversations.value);
// Work runs in the conversation: what it allows only while idle asks this.
const conversationWorking = computed(
  () =>
    agentWorking.value ||
    (!!props.conversationId && activity.workingIds.value.has(props.conversationId)),
);
// Why it isn't the user's move: what it shows asks this.
const currentActivity = computed(() => {
  if (agentWorking.value) return "turn";
  return props.conversationId ? activity.activity(props.conversationId) : null;
});

const currentWait = computed(() =>
  !agentWorking.value && props.conversationId
    ? activity.waitDetails(props.conversationId)
    : undefined,
);
// The verdict points at the reply, not at the later marker that carries it.
provide(inputRequestKey, computed(() => {
  const id = props.conversationId;
  if (!id) return null;
  const row = !agentWorking.value && activity.request(id);
  if (row) return { row, dismissed: false };
  const pending = pendingRequest(id);
  return pending ? { row: pending, dismissed: true } : null;
}));
const resumingInterrupted = ref(false);
const cancelling = ref(false);
const contextWindowSize = ref(0);
const toolProgress = ref<Record<string, ToolProgress>>({});
// Distributed via provide/inject so per-second tool-progress events reach
// only the running tool's component instead of re-rendering every message
// via a changed prop identity (see composables/toolProgress.ts).
provideToolProgress(toolProgress);
const htmlViews = useFeatureFlag("html-views");

const { pin: viewPin, views, activeView } = provideIframeVersions(messages);
const viewLabel = computed(() =>
  activeView.value ? `Close ${activeView.value.title}` : `Open ${views.value[0]?.title}`);
const pinKey = computed(() => `shelley:view:${props.conversationId}`);
watch([pinKey, htmlViews], ([key, enabled]) => {
  viewPin.value = enabled ? localStorage.getItem(key) ?? undefined : undefined;
}, { immediate: true });
watch(() => props.conversationId, (id) => {
  const saved = id ? Number(localStorage.getItem(`shelley:view-width:${id}`)) : NaN;
  const style = document.documentElement.style;
  if (Number.isFinite(saved) && saved > 0) style.setProperty("--app-split-width", `${saved}px`);
  else style.removeProperty("--app-split-width");
}, { immediate: true });
watch(viewPin, id => {
  if (!htmlViews.value) return;
  if (id) localStorage.setItem(pinKey.value, id);
  else localStorage.removeItem(pinKey.value);
});
function toggleView() {
  viewPin.value = activeView.value ? undefined : views.value[0]?.id;
}

const streamingText = ref("");
const streamingThinking = ref("");
const showToolsModal = ref(false);
const showProfilesModal = ref(false);
const profileToEdit = ref<string>();
function editProfiles(name?: string) {
  profileToEdit.value = name;
  showProfilesModal.value = true;
}
const availableTools = ref<Array<{ name: string; summary: string; default_on: boolean }>>([]);

const showScrollToBottom = ref(false);
// Keyboard shortcut for jumping to the newest message, surfaced in the
// scroll-to-bottom button's tooltip on desktop (mobile has no keyboard).
const isMac = navigator.platform.toUpperCase().includes("MAC");
const scrollToBottomShortcut = isMac ? "\u2318\u2193" : "Ctrl+\u2193";
const scrollToBottomTooltip = computed(() =>
  isMobile.value ? "Scroll to bottom" : `Scroll to bottom (${scrollToBottomShortcut})`,
);
const lastKnownMessageCount = ref<number | null>(null);
const composerInjectedText = ref<string | null>(null);
const terminalAutoFocusId = ref<string | null>(null);
const terminalPanelRef = ref<InstanceType<typeof TerminalPanel> | null>(null);

// ---- refs to DOM ----
const chatRootRef = ref<HTMLDivElement | null>(null);
const messagesContainerRef = ref<HTMLDivElement | null>(null);
const narrowChat = ref(false);
const compactComposer = computed(() => isMobile.value || narrowChat.value);
let autoCollapsedDrawer = false;
const MIN_SPLIT_CHAT_WIDTH = 380;
// Keep the fixed frame inside the transcript bounds.
watch([messagesContainerRef, () => !!activeView.value], ([messages, open], _, cleanup) => {
  const root = chatRootRef.value;
  if (!root || !messages || !open) {
    narrowChat.value = false;
    if (!open && autoCollapsedDrawer) {
      autoCollapsedDrawer = false;
      if (props.isDrawerCollapsed && props.onToggleDrawerCollapse) {
        props.onToggleDrawerCollapse();
      }
    }
    return;
  }
  const position = () => {
    const rect = messages.getBoundingClientRect();
    const bounds = root.getBoundingClientRect();
    root.style.setProperty("--view-top", `${rect.top}px`);
    root.style.setProperty("--view-left", `${bounds.left}px`);
    root.style.setProperty("--view-right", `${innerWidth - bounds.right}px`);
    root.style.setProperty("--view-width", `${bounds.width}px`);
    root.style.setProperty("--view-height", `${rect.height}px`);
    if (
      !isMobile.value &&
      !autoCollapsedDrawer &&
      !props.isDrawerCollapsed &&
      props.onToggleDrawerCollapse &&
      bounds.width > 0
    ) {
      const raw = parseFloat(document.documentElement.style.getPropertyValue("--app-split-width"));
      const splitW = Math.min(
        bounds.width * 0.7,
        Math.max(bounds.width * 0.3, Number.isFinite(raw) && raw > 0 ? raw : bounds.width * 0.5),
      );
      if (bounds.width - splitW < MIN_SPLIT_CHAT_WIDTH) {
        autoCollapsedDrawer = true;
        props.onToggleDrawerCollapse();
      }
    }
  };
  position();
  const observer = new ResizeObserver(position);
  observer.observe(messages);
  observer.observe(root);
  window.addEventListener("resize", position);
  cleanup(() => {
    observer.disconnect();
    window.removeEventListener("resize", position);
  });
}, { flush: "post" });
const conversationToc = ref<InstanceType<typeof ConversationTOC> | null>(null);
const messagesListRef = ref<HTMLDivElement | null>(null);
const bottomSentinelRef = ref<HTMLDivElement | null>(null);
const topSentinelRef = ref<HTMLDivElement | null>(null);

// ---- non-reactive refs (mutable closures) ----
let userScrolled = false;
let highlightTimeout: number | null = null;
let loadingFlag = false;
// undefined = none, null = bottom, number = saved position
let pendingScroll: number | null | undefined = undefined;
let loadingProgressDelay: number | null = null;
let currentConversationId: string | null = props.conversationId;
let conversationWatchInitialized = false;
let lastScrollToBottomTrigger = props.scrollToBottomTrigger ?? 0;
let conversationLoadEpoch = 0;
const transcriptLoad = shallowRef<Promise<void>>();
let catchingUp = false;
// Layout-free "is the viewport at/near the bottom" signal, maintained by the
// bottom sentinel's IntersectionObserver. Persisted (instead of a raw scrollTop)
// so a reload restores to the true bottom even when content-visibility:auto
// chunks report inflated contain-intrinsic-size estimates that make scrollHeight
// unreliable. New conversations start pinned to the bottom.
let atBottom = true;
// Scroll bookkeeping shared by handleScroll and the ResizeObserver, declared
// here (not next to that logic further down) because the immediate
// conversationId watch resets them during setup; a `let` still in its TDZ at
// that point throws and leaves the composer stuck disabled. See the
// ResizeObserver setup for what they mean.
let lastListHeight = 0;
let clampBudget = 0;
let lastContainerHeight = 0;
// The IntersectionObserver's raw view of the bottom sentinel. Unlike atBottom
// (which handleScroll also flips on inferred scroll-ups) this only changes
// when the sentinel actually enters/leaves the viewport, so the container
// ResizeObserver can use it to recognize clamps that left us at the bottom.
let sentinelAtBottom = true;
// When handleScroll last inferred a user scroll-up from a scrollTop drop, and
// by how much. A container-growth clamp normally reaches the ResizeObserver
// before its scroll event, but a forced reflow (anything reading layout right
// after the DOM change) flushes the clamp early so the scroll event lands
// first; the ResizeObserver uses these to retroactively undo that misread.
let inferredScrollUpAt = -Infinity;
let inferredScrollUpDelta = 0;
// A persisted bottom restore remains semantic until confirmed user
// navigation. Transient startup clamps must not replace it with a pixel
// offset; a bare scroll waits for the bottom sentinel to confirm navigation.
let savedBottomRestoration: "seeking" | "following" | null = null;
let pendingBareRestorationScroll = false;
let restorationConfirmationFrame: number | null = null;
// Last scroll gesture: an upward wheel, a scroll key, or a press on the list
// (taken back on release if it didn't scroll; see endPress). A scroll-up
// near a real gesture must never be undone as a clamp misread.
let lastScrollGestureAt = -Infinity;
// Last scroll event on the messages container, whatever its cause. Used by
// the bottom sentinel's IntersectionObserver to tell "the user scrolled away"
// from "the list grew above the viewport": growth (a tail-first sweep mount
// laying out near the viewport, an image decoding) moves the sentinel out of
// the near-bottom zone WITHOUT any scroll event, and must not disarm follow.
let lastScrollEventAt = -Infinity;
let hiddenAt: number | null = null;
let lastGeneration: { id: string | null; gen: number } | null = null;

// ---- tail-first chunk mounting ----
//
// Mounting a 20k-message transcript takes seconds of main-thread time even
// though content-visibility:auto keeps off-screen chunks unlaid-out — the
// cost is creating the Vue subtrees and DOM nodes themselves. So on load,
// only the last INITIAL_TAIL_CHUNKS chunks mount (>= tailFloor); everything
// above renders as a fixed-height PendingChunk placeholder, and a background
// sweep mounts the rest TOP-DOWN (sweptTop watermark descends the history
// oldest-first) during idle time.
//
// Top-down matters: the placeholder height matches .messages-chunk's
// contain-intrinsic-size estimate, and a chunk mounted far above the
// viewport books at that same estimate until first laid out — so each sweep
// swap is height-neutral and needs no scroll compensation. Mounting
// floor-adjacent chunks first would put them inside the browser's
// content-visibility proximity margin, where they lay out (and deflate)
// immediately under the reader. With the 4-chunk tail the floor boundary
// sits many thousands of pixels above the scrollport, so even the final
// sweep steps stay estimate-booked. Deflation only happens when the user
// scrolls up to content — the pre-existing clamp machinery's job.
//
// Placeholders scrolled near the viewport reveal themselves early (see
// PendingChunk), and TOC/fragment jumps reveal their target's chunk through
// revealChunkTarget, so nothing the user can reach stays a placeholder.
// Reveals are tracked by chunk KEY (stable under mid-history renumbering);
// the floor is positional but self-corrects: floorKey is re-located on every
// render-model rebuild and the floor/watermark shift with it.
//
// Known best-effort windows (the sweep drains a 21k-message history in
// ~3s Chromium / ~6s Safari, so these are brief): find-in-page and
// select-all miss unmounted history; printing mid-sweep prints placeholder
// bands (beforeprint triggers reveals, but the mount is async).
const INITIAL_TAIL_CHUNKS = 4; // ~200 rows at RENDER_CHUNK_SIZE=50
const SWEEP_CHUNKS_PER_STEP = 4;
const tailFloor = ref(0);
const sweptTop = ref(0);
const revealedChunks = reactive(new Set<string>());
// Keys of the expanded carried bands of this conversation and view.
const expandedCarriedBands = reactive(new Set<string>());
let tailSweepToken = 0;
let tailPrimedFor: string | null = null;
let tailFloorKey: string | null = null;
let pendingIdle: (() => void) | null = null;

// Test knob: e2e tests can't practically seed 500+ rows, so they shrink the
// tail/chunks and/or freeze the sweep via localStorage (same tab-scoped
// pattern as ff:* overrides). Values are clamped to sane minimums so a
// malformed override can't hang chunking (chunkSize 0) or hide the tail.
function tailFirstTestOverrides(): { tailChunks?: number; sweep?: boolean; chunkSize?: number } {
  try {
    const raw = localStorage.getItem("shelley.tailFirstTest");
    if (!raw) return {};
    const parsed = JSON.parse(raw) as {
      tailChunks?: unknown;
      sweep?: unknown;
      chunkSize?: unknown;
    };
    const posInt = (v: unknown): number | undefined =>
      typeof v === "number" && Number.isInteger(v) && v >= 1 ? v : undefined;
    return {
      tailChunks: posInt(parsed.tailChunks),
      sweep: typeof parsed.sweep === "boolean" ? parsed.sweep : undefined,
      chunkSize: posInt(parsed.chunkSize),
    };
  } catch {
    return {};
  }
}

// Chunk keys in globalIndex order. O(total chunks) but only evaluated when
// the floor machinery needs it (priming, reveals, and the floor-relocation
// watcher below).
const chunkKeysByIndex = computed<string[]>(() => {
  const keys: string[] = [];
  for (const block of renderModel.value) {
    for (const chunk of block.chunks) keys.push(chunk.key);
  }
  return keys;
});

function cancelPendingIdle(): void {
  pendingIdle?.();
  pendingIdle = null;
}

function resetTailFirst(): void {
  tailSweepToken++;
  cancelPendingIdle();
  tailFloor.value = 0;
  sweptTop.value = 0;
  revealedChunks.clear();
  tailPrimedFor = null;
  tailFloorKey = null;
}

/** Install the mount floor for the current render model and start the sweep.
 * Shared by primeTailFirstMount and the floor-relocation watcher's
 * lost-anchor fallback. Keeps revealedChunks: keys are stable, so regions
 * the user already visited stay mounted across a re-establish. */
function establishTailFloor(): void {
  const overrides = tailFirstTestOverrides();
  const tailChunks = overrides.tailChunks ?? INITIAL_TAIL_CHUNKS;
  const keys = chunkKeysByIndex.value;
  const floor = Math.max(0, keys.length - tailChunks);
  if (floor <= 0) return;
  tailPrimedFor = currentConversationId;
  tailFloor.value = floor;
  tailFloorKey = keys[floor];
  sweptTop.value = 0;
  if (overrides.sweep !== false) startTailSweep();
}

/** Set the mount floor for the just-loaded conversation. Idempotent per
 * conversation — but only once a floor was actually established: the
 * reveal→incremental-tail→finish path calls this twice, and when the first
 * call saw a small partial cache (floor 0) the second call must still be
 * able to install a floor for the full network snapshot. */
function primeTailFirstMount(): void {
  if (tailPrimedFor === currentConversationId) return;
  establishTailFloor();
}

// The floor and watermark are positional; chunk keys are not. A watcher
// registered below renderModel's definition (TDZ) re-locates the floor
// anchor on every render-model rebuild — see relocateTailFloor.
function relocateTailFloor(): void {
  if (tailFloor.value <= 0 || tailPrimedFor !== currentConversationId) return;
  const keys = chunkKeysByIndex.value;
  const idx = tailFloorKey ? keys.indexOf(tailFloorKey) : -1;
  if (idx === -1) {
    tailSweepToken++;
    cancelPendingIdle();
    establishTailFloor();
    if (tailFloor.value <= 0) resetTailFirst();
    return;
  }
  const delta = idx - tailFloor.value;
  if (delta !== 0) {
    tailFloor.value = idx;
    // Shifting the watermark with the floor errs toward mounting extra
    // chunks near it (benign) rather than unmounting swept history.
    sweptTop.value = Math.max(0, Math.min(sweptTop.value + delta, idx));
  }
}

type IdleDeadlineLike = { timeRemaining(): number };
/** Schedule cb for idle time; returns a cancel function. The setTimeout
 * fallback (Safari has no requestIdleCallback) uses a frame-ish delay: with
 * ~150 steps for a 21k-message history, 50ms/step stretched the sweep to
 * 12s of find-in-page-missing-history, while 16ms keeps it ~3s and the
 * nextTick between steps still yields to patches and input. */
function scheduleIdle(cb: (deadline?: IdleDeadlineLike) => void): () => void {
  if (typeof requestIdleCallback === "function") {
    const id = requestIdleCallback(cb, { timeout: 500 });
    return () => cancelIdleCallback(id);
  }
  const id = window.setTimeout(() => cb(), 16);
  return () => clearTimeout(id);
}

function startTailSweep(): void {
  const token = ++tailSweepToken;
  cancelPendingIdle();
  const step = (deadline?: IdleDeadlineLike) => {
    pendingIdle = null;
    if (token !== tailSweepToken) return;
    if (tailFloor.value <= 0 || sweptTop.value >= tailFloor.value) return;
    // Pause while the user is actively scrolling: a mount landing mid-fling
    // competes with scroll frames, and if the fling is heading into the
    // swept region the near-viewport reveal path covers it anyway.
    if (performance.now() - lastScrollGestureAt < 250) {
      pendingIdle = scheduleIdle(step);
      return;
    }
    // Under deadline pressure (timeout-fired callback, busy frame) mount one
    // chunk instead of a full batch so the sweep never contributes a long
    // task to a streaming or scrolling frame.
    const n = deadline && deadline.timeRemaining() < 8 ? 1 : SWEEP_CHUNKS_PER_STEP;
    sweptTop.value = Math.min(tailFloor.value, sweptTop.value + n);
    // Let Vue patch the newly mounted chunks before booking the next step, so
    // one idle callback never batches multiple steps into a single long task.
    void nextTick(() => {
      if (token !== tailSweepToken) return;
      pendingIdle = scheduleIdle(step);
    });
  };
  pendingIdle = scheduleIdle(step);
}

function revealChunk(globalIndex: number): void {
  if (globalIndex < 0) return;
  const keys = chunkKeysByIndex.value;
  // Look-behind: the near-viewport observer only fires on scrollport entry
  // (clipped by the scroll container), so pre-reveal a couple of chunks
  // above to keep upward scrolling ahead of the mount cost.
  for (let i = Math.max(0, globalIndex - 2); i <= globalIndex; i++) {
    const key = keys[i];
    if (key) revealedChunks.add(key);
  }
}

// message_id / tool_use_id → chunk globalIndex, for TOC and #fragment jumps
// into unmounted history. Built lazily (only on a jump) and cached per
// render-model identity. During streaming the model identity changes every
// delta, so consecutive jumps may each pay the O(nodes) walk — acceptable
// for an explicitly user-initiated action.
interface ChunkTargetIndex {
  byMessage: Map<string, number>;
  byTool: Map<string, number>;
  // Normalized 8-char fragment prefix → index (the TOC's #m-…/#t-… scheme),
  // precomputed so fragment resolution (which retries on a timer) is O(1).
  byMessageFrag: Map<string, number>;
  byToolFrag: Map<string, number>;
  // Message id → key of the carried band it is in.
  bandByMessage: Map<string, string>;
}
const chunkTargetIndexCache = new WeakMap<GenerationBlock[], ChunkTargetIndex>();

function fragPrefix(id: string): string {
  return id.replace(/[^a-zA-Z0-9]/g, "").slice(0, 8);
}

function collectChunkTargets(
  node: RenderNode,
  index: number,
  into: ChunkTargetIndex,
  band?: string,
): void {
  switch (node.kind) {
    case "message":
      if (node.item.message) {
        into.byMessage.set(node.item.message.message_id, index);
        into.byMessageFrag.set(fragPrefix(node.item.message.message_id), index);
        if (band) into.bandByMessage.set(node.item.message.message_id, band);
      }
      break;
    case "tool-call":
      if (node.item.toolUseId) {
        into.byTool.set(node.item.toolUseId, index);
        if (band && node.item.toolResultMessageId) into.bandByMessage.set(node.item.toolResultMessageId, band);
        into.byToolFrag.set(fragPrefix(node.item.toolUseId), index);
      }
      break;
    case "carried-band":
      for (const child of node.children) collectChunkTargets(child, index, into, node.key);
      break;
  }
}

function chunkTargetIndex(): ChunkTargetIndex {
  const model = renderModel.value;
  let idx = chunkTargetIndexCache.get(model);
  if (!idx) {
    idx = {
      byMessage: new Map(),
      byTool: new Map(),
      byMessageFrag: new Map(),
      byToolFrag: new Map(),
      bandByMessage: new Map(),
    };
    for (const block of model) {
      for (const chunk of block.chunks) {
        for (const node of chunk.nodes) collectChunkTargets(node, chunk.globalIndex, idx);
      }
    }
    chunkTargetIndexCache.set(model, idx);
  }
  return idx;
}

/** Ensure the chunk containing the target is mounted. Returns true when the
 * target was found in not-fully-mounted history; callers should re-query the
 * DOM after the next tick. Fragments use the TOC's normalized 8-char prefix
 * scheme. */
function revealChunkTarget(target: {
  messageId?: string;
  toolUseId?: string;
  fragment?: string;
}): boolean {
  if (tailFloor.value <= 0 || sweptTop.value >= tailFloor.value) return false;
  const idx = chunkTargetIndex();
  let found: number | undefined;
  if (target.messageId !== undefined) found = idx.byMessage.get(target.messageId);
  else if (target.toolUseId !== undefined) found = idx.byTool.get(target.toolUseId);
  else if (target.fragment) {
    if (target.fragment.startsWith("m-")) found = idx.byMessageFrag.get(target.fragment.slice(2));
    else if (target.fragment.startsWith("t-")) found = idx.byToolFrag.get(target.fragment.slice(2));
  }
  if (found === undefined) return false;
  // A jump usually precedes reading around the target: reveal one chunk of
  // look-ahead below it too (revealChunk covers the look-behind above).
  revealChunk(found);
  const keys = chunkKeysByIndex.value;
  const below = keys[found + 1];
  if (below) revealedChunks.add(below);
  return true;
}

provide(chunkMountKey, {
  floor: tailFloor,
  sweptTop,
  revealed: revealedChunks,
  reveal: revealChunk,
  revealTarget: revealChunkTarget,
  expandedBands: expandedCarriedBands,
});
watch(() => activeView.value?.id, id => {
  if (id) revealChunkTarget({ toolUseId: id });
}, { flush: "post", immediate: true });

const links = window.__SHELLEY_INIT__?.links || [];
const hostname = window.__SHELLEY_INIT__?.hostname || "localhost";

// ---- tool overrides (persisted) ----
const TOOL_OVERRIDES_KEY = "shelley.toolOverrides";
function readToolOverrides(): Record<string, "on" | "off"> {
  try {
    const parsed = JSON.parse(localStorage.getItem(TOOL_OVERRIDES_KEY) ?? "null");
    const clean: Record<string, "on" | "off"> = {};
    if (parsed && typeof parsed === "object") {
      for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
        if (v === "on" || v === "off") clean[k] = v;
      }
    }
    return clean;
  } catch {
    return {};
  }
}
// output_html succeeds output_iframe: as for saved settings
// (db/schema/085-output-html.sql), once.
const OUTPUT_HTML_KEY = "shelley.toolOverrides.outputHtml";
function withOutputHtml(overrides: Record<string, "on" | "off">) {
  try {
    if (localStorage.getItem(OUTPUT_HTML_KEY)) return overrides;
    if (overrides.output_iframe === "off" && !overrides.output_html) {
      overrides = { ...overrides, output_html: "off" };
      localStorage.setItem(TOOL_OVERRIDES_KEY, JSON.stringify(overrides));
    }
    localStorage.setItem(OUTPUT_HTML_KEY, "1");
  } catch {
    /* ignore */
  }
  return overrides;
}
const toolOverrides = ref(withOutputHtml(readToolOverrides()));
function setToolOverrides(next: Record<string, "on" | "off">) {
  toolOverrides.value = next;
  try {
    if (Object.keys(next).length === 0) localStorage.removeItem(TOOL_OVERRIDES_KEY);
    else localStorage.setItem(TOOL_OVERRIDES_KEY, JSON.stringify(next));
  } catch {
    /* ignore */
  }
}

// ---- auto compaction nudge threshold (persisted) ----
// Kept as a profile keeps it, 0 for the default, so that it follows the
// default when that changes. The old key kept the default spelled out, when
// that was 250k; any other pick carries over.
const COMPACT_NUDGE_KEY = "shelley.compactNudge";
const OLD_COMPACT_NUDGE_KEY = "shelley.compactNudgeTokens";
const oldCompactNudge = Number(localStorage.getItem(OLD_COMPACT_NUDGE_KEY));
if (oldCompactNudge) {
  localStorage.removeItem(OLD_COMPACT_NUDGE_KEY);
  try {
    if (localStorage.getItem(COMPACT_NUDGE_KEY) === null && oldCompactNudge !== 250_000) {
      localStorage.setItem(COMPACT_NUDGE_KEY, String(oldCompactNudge));
    }
  } catch {
    /* ignore */
  }
}
const compactNudgeTokens = ref<number>(
  Number(localStorage.getItem(COMPACT_NUDGE_KEY)) || DEFAULT_COMPACT_NUDGE_TOKENS,
);
function setCompactNudgeTokens(tokens: number) {
  compactNudgeTokens.value = tokens;
  try {
    localStorage.setItem(
      COMPACT_NUDGE_KEY,
      String(tokens === DEFAULT_COMPACT_NUDGE_TOKENS ? 0 : tokens),
    );
  } catch {
    /* ignore */
  }
}

// ---- profiles, and the settings knob ----
// The composer's settings are the persisted picks above, started from a
// profile; a conversation's are server state. The knob (the model picker,
// plus the tools and profiles modals) shows and changes whichever is in
// effect.
const { profiles } = useProfiles();
onMounted(() =>
  reloadProfiles().catch((err) => {
    error.value = err instanceof Error ? err.message : String(err);
  }),
);
// The profile picked in the composer, unless that's the default: then ""
// follows whichever profile is the default.
const PROFILE_KEY = "shelley.profile";
const storedProfile = ref(localStorage.getItem(PROFILE_KEY) || "");
// The profile whose settings the composer took last; the picks made since
// survive a reload.
const APPLIED_PROFILE_KEY = "shelley.profileApplied";
const appliedProfile = ref(localStorage.getItem(APPLIED_PROFILE_KEY) || "");
const composerProfile = computed(
  () =>
    profiles.value.find((p) => p.name === storedProfile.value) ??
    profiles.value.find((p) => p.default),
);
function applyComposerProfile(p: Profile) {
  appliedProfile.value = p.name;
  localStorage.setItem(APPLIED_PROFILE_KEY, p.name);
  // The server's default model when the profile names none.
  setSelectedCombination(currentModelId(models.value, p.model || serverDefaultModel()), null);
  const model = selectedModel.value;
  setThinkingLevel(thinkingLevelForModel(model, (p.thinking_level || "default") as ThinkingLevel));
  setToolOverrides({ ...p.tool_overrides });
  setCompactNudgeTokens(p.compact_nudge_tokens || DEFAULT_COMPACT_NUDGE_TOKENS);
}
function selectComposerProfile(name: string) {
  const p = profiles.value.find((candidate) => candidate.name === name);
  if (!p) return;
  storedProfile.value = p.default ? "" : name;
  localStorage.setItem(PROFILE_KEY, storedProfile.value);
  applyComposerProfile(p);
}

// Whether the status bar shows a conversation under way rather than the
// composer (see ChatStatusContent), including while it loads.
const conversationLive = computed(
  () => !!props.conversationId && !props.currentConversation?.is_draft,
);
// What the composer shows: the settings a new conversation starts with.
const composerSettings = computed<Settings>(() => ({
  model: selectedModel.value,
  thinking_level: thinkingLevel.value === "default" ? "" : thinkingLevel.value,
  tool_overrides: toolOverrides.value,
  tools_default_off: composerProfile.value?.tools_default_off || false,
  // The picker can't leave it unset; 0 is what a profile stores for that.
  compact_nudge_tokens:
    compactNudgeTokens.value === DEFAULT_COMPACT_NUDGE_TOKENS ? 0 : compactNudgeTokens.value,
  idle_compaction_minutes: composerProfile.value?.idle_compaction_minutes || 0,
  idle_compaction_prompt: composerProfile.value?.idle_compaction_prompt || "",
  cache_keep_warm_minutes: composerProfile.value?.cache_keep_warm_minutes || 0,
  system_prompt: composerProfile.value?.system_prompt || "",
  disable_notifications: composerProfile.value?.disable_notifications || false,
}));
const settingsInEffect = computed<{ profile: string; settings: Settings }>(() => {
  const conv = props.currentConversation;
  if (conversationLive.value) {
    const opts = conversationOptions.value;
    return {
      profile: opts.profile || "",
      settings: {
        model: conv?.model ? currentModelId(models.value, conv.model) : "",
        thinking_level: opts.thinking_level || "",
        tool_overrides: opts.tool_overrides || {},
        tools_default_off: opts.tools_default_off || false,
        compact_nudge_tokens: opts.compact_nudge_tokens || 0,
        idle_compaction_minutes: opts.idle_compaction_minutes || 0,
        idle_compaction_prompt: opts.idle_compaction_prompt || "",
        cache_keep_warm_minutes: opts.cache_keep_warm_minutes || 0,
        system_prompt: opts.system_prompt || "",
        disable_notifications: opts.disable_notifications || false,
      },
    };
  }
  return { profile: composerProfile.value?.name || "", settings: composerSettings.value };
});
// The composer takes on its profile's settings when that becomes another
// one: on first load, when its profile is deleted, or when it follows the
// default and another is made the default.
watch([composerProfile, () => conversationLive.value], ([p, live]) => {
  if (!p || live || p.name === appliedProfile.value) return;
  applyComposerProfile(p);
});
// A conversation's model shows in the picker while it's open (see the
// conversation watch below); back in the composer, its own pick returns.
watch(
  () => conversationLive.value,
  (live) => {
    if (live) return;
    const preferred = storedSelectedModel();
    selectedModel.value = pickInitialModel(models.value, preferred, discoveryIncomplete.value);
  },
);
// Switches whichever settings are in effect to the named profile's.
async function useProfile(name: string) {
  if (conversationLive.value) await updateConversationSettings({ profile: name });
  else selectComposerProfile(name);
}
async function applyTools(overrides: Record<string, "on" | "off">, nudge: number) {
  if (conversationLive.value) {
    await updateConversationSettings({ tool_overrides: overrides, compact_nudge_tokens: nudge });
    return;
  }
  setToolOverrides(overrides);
  setCompactNudgeTokens(nudge);
}
// The composer takes on an edit to its profile; a conversation under way
// keeps its settings until switched to the profile again.
function onProfileSaved(name: string) {
  const p = composerProfile.value;
  if (!conversationLive.value && p?.name === name) applyComposerProfile(p);
}
// Changes the tools or the nudge in effect, each on its own, worked out from
// the settings in effect when made: see changeConversationSettings.
function changeToolSettings(
  change: (s: Settings) => Pick<SettingsChange, "tool_overrides" | "compact_nudge_tokens"> | null,
) {
  if (conversationLive.value) return changeConversationSettings(change);
  const c = change(settingsInEffect.value.settings);
  if (c?.tool_overrides) setToolOverrides(c.tool_overrides);
  if (c?.compact_nudge_tokens !== undefined) {
    setCompactNudgeTokens(c.compact_nudge_tokens || DEFAULT_COMPACT_NUDGE_TOKENS);
  }
}
// A conversation started with -no-tools has only the tools turned on.
const conversationNoTools = computed(
  () => conversationLive.value && !!conversationOptions.value.disable_all_tools,
);
const effectiveToolsOff = computed(
  () => conversationNoTools.value || !!settingsInEffect.value.settings.tools_default_off,
);
const knob = computed<SettingsKnob>(() => {
  const { profile, settings } = settingsInEffect.value;
  const noTools = effectiveToolsOff.value;
  const p = profiles.value.find((candidate) => candidate.name === profile);
  const inProject = !!p?.project && conversationLive.value;
  return {
    profiles: inProject ? [p] : profiles.value.filter((candidate) => !candidate.project),
    inProject,
    profile,
    changes: p ? settingsDifferences(p, settings, models.value, availableTools.value) : [],
    // Auto compaction has its own section.
    toolChanges: settingsDifferences(
      { ...settings, tool_overrides: {}, tools_default_off: false, compact_nudge_tokens: 0 },
      { ...settings, tools_default_off: noTools },
      models.value,
      availableTools.value,
    ).filter((c) => !(c.kind === "tool" && c.name === COMPACT_IN_PLACE_TOOL) && c.kind !== "nudge"),
    autoCompaction: {
      on: toolOn(
        settings.tool_overrides,
        COMPACT_IN_PLACE_TOOL,
        availableTools.value,
        conversationNoTools.value,
      ),
      nudge: settings.compact_nudge_tokens || DEFAULT_COMPACT_NUDGE_TOKENS,
      needed: settings.idle_compaction_minutes > 0,
    },
    // The choice in effect changes nothing, however spelled: Assistant's
    // explicit "on" stays.
    setAutoCompaction: (on) =>
      changeToolSettings((s) =>
        toolOn(
          s.tool_overrides,
          COMPACT_IN_PLACE_TOOL,
          availableTools.value,
          conversationNoTools.value,
        ) === on
          ? null
          : {
              tool_overrides: withTool(
                s.tool_overrides,
                COMPACT_IN_PLACE_TOOL,
                on,
                availableTools.value,
                conversationNoTools.value,
              ),
            },
      ),
    setCompactNudge: (tokens) =>
      changeToolSettings((s) =>
        (s.compact_nudge_tokens || DEFAULT_COMPACT_NUDGE_TOKENS) === tokens
          ? null
          : { compact_nudge_tokens: tokens === DEFAULT_COMPACT_NUDGE_TOKENS ? 0 : tokens },
      ),
    selectProfile: useProfile,
    updateProfile: async () => {
      await profilesApi.update(profile, settingsOf(settings, p));
      await reloadProfiles();
    },
    saveAsProfile: async (name, grants) => {
      const registry = grants.length ? await executableToolsApi.list() : undefined;
      await profilesApi.create(name, settingsOf(settings, p), undefined, grants, registry?.revision);
      await reloadProfiles();
      // The settings are now this profile's; this only relabels them.
      await useProfile(name);
    },
    configureTools: () => (showToolsModal.value = true),
    editProfiles,
  };
});

// ---- per-conversation localStorage helpers ----
function msgCountKey(): string | null {
  return props.conversationId ? `shelley_msg_count_${props.conversationId}` : null;
}
function saveMsgCount(count: number) {
  const key = msgCountKey();
  if (!key) return;
  try {
    localStorage.setItem(key, String(count));
  } catch {
    /* ignore */
  }
}
function loadMsgCount(): number | null {
  const key = msgCountKey();
  if (!key) return null;
  try {
    const v = localStorage.getItem(key);
    if (v == null) return null;
    const n = Number(v);
    return Number.isFinite(n) ? n : null;
  } catch {
    return null;
  }
}
function scrollKey(): string | null {
  return props.conversationId ? `shelley_scroll_${props.conversationId}` : null;
}
type ReadingAnchor = { messageId?: string; toolUseId?: string; offset: number };
function readingAnchor(container: HTMLElement, quick = false): ReadingAnchor | null {
  const { top, bottom, left, width } = container.getBoundingClientRect();
  const step = quick ? Math.max(24, (bottom - top) / 4) : 24;
  for (let y = top + 4; y < bottom; y += step) {
    let el = document.elementFromPoint(left + width / 2, y);
    while (el instanceof HTMLElement && el !== container && container.contains(el)) {
      const anchor = el.dataset.messageId || el.dataset.toolUseId ? el : el.previousElementSibling;
      if (anchor instanceof HTMLElement && (anchor.dataset.messageId || anchor.dataset.toolUseId)) {
        return { messageId: anchor.dataset.messageId, toolUseId: anchor.dataset.toolUseId, offset: anchor.getBoundingClientRect().top - top };
      }
      el = el.parentElement;
    }
  }
  if (quick) return null;
  for (const el of container.querySelectorAll<HTMLElement>("[data-message-id],[data-tool-use-id]")) {
    const rect = el.getBoundingClientRect();
    if (rect.bottom <= top || rect.top >= bottom || !rect.width) continue;
    return { messageId: el.dataset.messageId, toolUseId: el.dataset.toolUseId, offset: rect.top - top };
  }
  return null;
}
async function restoreAnchor(container: HTMLElement, anchor: ReadingAnchor) {
  if (revealChunkTarget(anchor)) await nextTick();
  if (container !== messagesContainerRef.value) return;
  const selector = anchor.messageId ? `[data-message-id="${CSS.escape(anchor.messageId)}"]` :
    `[data-tool-use-id="${CSS.escape(anchor.toolUseId!)}"]`;
  const el = container.querySelector(selector);
  if (el) {
    const delta = el.getBoundingClientRect().top - container.getBoundingClientRect().top - anchor.offset;
    if (Math.abs(delta) > 1) container.scrollTop += delta;
  }
}
function saveScroll(scrollTop: number, quick = false) {
  const key = scrollKey();
  if (!key) return;
  // Prepending older pages shifts pixel offsets, so anchor partial histories to a message.
  if (hasOlder.value && !atBottom && !savedBottomRestoration && messagesContainerRef.value) {
    const anchor = readingAnchor(messagesContainerRef.value, quick);
    if (anchor) {
      localStorage.setItem(key, JSON.stringify(anchor));
      return;
    }
    if (quick) return;
  }
  // When we're at the bottom, persist a sentinel rather than the numeric
  // offset. content-visibility:auto chunks report estimated heights for
  // off-screen content, so a saved offset can no longer sit at the bottom
  // after a reload (scrollHeight is inflated) — which silently disarmed
  // auto-follow. Restoring the sentinel re-pins to the real bottom instead.
  localStorage.setItem(
    key,
    savedBottomRestoration !== null || atBottom ? "bottom" : String(scrollTop),
  );
}
function loadScroll(): number | null {
  const key = scrollKey();
  if (!key) return null;
  const v = localStorage.getItem(key);
  // A fresh visit needs the same protection from startup layout clamps as a
  // saved bottom position; neither is released until the user navigates away.
  savedBottomRestoration = v == null || v === "bottom" ? "seeking" : null;
  clearPendingRestorationScroll();
  // null (no value) and the "bottom" sentinel both mean "restore to bottom".
  if (v == null || v === "bottom") return null;
  if (v.startsWith("{")) {
    try {
      const parsed = JSON.parse(v);
      if (
        parsed &&
        typeof parsed === "object" &&
        (typeof parsed.messageId === "string" || typeof parsed.toolUseId === "string") &&
        typeof parsed.offset === "number" &&
        Number.isFinite(parsed.offset)
      ) {
        pendingReadingAnchor = parsed;
        return 0;
      }
    } catch {
      // Malformed saved anchor; fall back to bottom.
    }
    savedBottomRestoration = "seeking";
    return null;
  }
  const n = Number(v);
  return Number.isFinite(n) ? n : null;
}

// ---- derived ----
const conversationInterrupted = computed(() => {
  const conversation = props.currentConversation;
  return (
    !!conversation?.turn_interrupted && !conversation.parent_conversation_id && !agentWorking.value
  );
});
watch(conversationInterrupted, (interrupted) => {
  if (!interrupted) resumingInterrupted.value = false;
});

const selectedModelInfo = computed(() => models.value.find((m) => m.id === selectedModel.value));
// 0 when the model's context window is unknown: the readout then shows the
// count alone rather than a made-up denominator.
const maxContextTokens = computed(() => selectedModelInfo.value?.max_context_tokens || 0);

// The usage walk below is only consumed by the context usage popup's cost
// graph, which isn't mounted until the popup is first opened. Until then this
// stays false and the computed returns empty, so a conversation whose cost the
// user never asks about pays nothing on the streaming path. ContextUsageBar
// flips it via onUsageNeeded — on hover/focus as a head start, and on the
// popover's show event as the guarantee — and it stays flipped for the rest of
// the conversation: the popup can be reopened, and a stale graph would be worse
// than the walk. This is what the token-cost-graph feature flag used to gate;
// it is reset per conversation with the memo caches below.
const usageWanted = ref(false);

// Per-LLM-call usage entries for the token cost graph (see utils/usageData).
const usageData = computed<UsageData>(() => {
  if (!usageWanted.value || hasOlder.value) return { entries: [], otherRows: [] };
  perfCount("chat.usageEntries");
  return buildUsageData(messages.value);
});
const usageEntries = computed<UsageEntry[]>(() => usageData.value.entries);
const otherUsageRows = computed<OtherUsageRow[]>(() => usageData.value.otherRows);

watch(
  selectedModelInfo,
  (model) => {
    // A conversation under way has its own level.
    if (!model || conversationLive.value) return;
    const rounded = thinkingLevelForModel(model.id, thinkingLevel.value);
    if (rounded !== thinkingLevel.value) setThinkingLevel(rounded);
  },
  { immediate: true },
);

const conversationThinkingLevel = computed<string | null>(
  () => conversationOptions.value.thinking_level || null,
);

// Whether this conversation has the compact_in_place tool on: by default, as
// started, or since the Compact in Place button enabled it.
const compactInPlaceEnabled = computed(() =>
  toolOn(
    conversationToolOverrides.value,
    COMPACT_IN_PLACE_TOOL,
    availableTools.value,
    conversationOptions.value.disable_all_tools,
  ),
);

// Whether the agent is told its context size as it grows (contextNudger in
// server/compact_in_place.go). The Compact in Place button enables the tool
// without nudges, and /btw readers run without the tool whatever their
// options say (ensureLoop).
const contextNudgesOn = computed(
  () =>
    compactInPlaceEnabled.value &&
    !conversationOptions.value.disable_compact_nudges &&
    conversationOptions.value.kind !== "btw_reader",
);

const displayTitle = computed(() => {
  if (props.isAssistant) return "Assistant";
  const slug = props.currentConversation?.slug;
  return slug || "Shelley";
});
// A click on the title renames the conversation, but not the Assistant's,
// titled "Assistant" here, or a draft's.
const titleEditable = computed(
  () =>
    !!props.conversationId &&
    !props.isAssistant &&
    !!props.currentConversation?.slug &&
    !props.currentConversation.is_draft,
);
async function renameFromTitle(title: string) {
  const slug = titleSlug(title);
  if (!slug || slug === props.currentConversation?.slug) return;
  const conversation = await api.renameConversation(props.conversationId!, slug);
  props.onConversationUpdate?.(conversation);
}

const tagDraft = ref<{ id: string; tags: string[] } | null>(null);
const knownTags = computed(() =>
  offeredTags(props.conversations, [])
    .slice(0, 60)
    .map(({ tag }) => tag),
);
function onTagsSaved(conversation: Conversation) {
  tagDraft.value = null;
  props.onConversationUpdate?.(conversation);
}

const renameDraft = ref<{
  conversationId: string;
  originalName: string;
  name: string;
  generating: boolean;
} | null>(null);
const renameInput = ref<HTMLInputElement | null>(null);
const renameSaving = ref(false);
const renameError = ref("");
watch(renameInput, (input) => {
  input?.focus();
  input?.select();
});
watch(
  () => props.conversationId,
  () => {
    tagDraft.value = null;
    renameDraft.value = null;
  },
);

function closeRename() {
  if (!renameSaving.value) renameDraft.value = null;
}

async function suggestRename() {
  const draft = renameDraft.value;
  if (!draft || draft.generating || renameSaving.value) return;
  renameError.value = "";
  draft.generating = true;
  try {
    const { slug } = await apiJSON<{ slug: string }>(
      `/api/conversation/${encodeURIComponent(draft.conversationId)}/rename-suggestion`,
      "Failed to suggest a name",
      "POST",
    );
    if (renameDraft.value === draft) draft.name = slug;
  } catch (err) {
    if (renameDraft.value === draft) {
      renameError.value = err instanceof Error ? err.message : "Failed to suggest a name";
    }
  } finally {
    draft.generating = false;
  }
}

async function confirmRename() {
  const draft = renameDraft.value;
  if (
    !draft ||
    draft.generating ||
    renameSaving.value ||
    draft.conversationId !== props.conversationId
  ) {
    return;
  }
  const slug = titleSlug(draft.name);
  if (!slug) return;
  renameSaving.value = true;
  renameError.value = "";
  try {
    if (draft.name !== draft.originalName && slug !== props.currentConversation?.slug) {
      const conversation = await api.renameConversation(draft.conversationId, slug);
      props.onConversationUpdate?.(conversation);
    }
    if (renameDraft.value === draft) renameDraft.value = null;
  } catch (err) {
    if (renameDraft.value === draft) {
      renameError.value = err instanceof Error ? err.message : "Failed to rename conversation";
    }
  } finally {
    renameSaving.value = false;
  }
}

const hasCwd = computed(() => !!(props.currentConversation?.cwd || selectedCwd.value));
const gitActions = computed(() => hasCwd.value);
const canArchive = computed(
  () =>
    !!props.conversationId &&
    !!props.onArchiveConversation &&
    !props.currentConversation?.archived,
);
// The server checks this exact turn again before archiving.
const finishedChat = computed(() => {
  const id = props.conversationId;
  if (!id || !canArchive.value || agentWorking.value || sending.value || loading.value) return;
  if (
    !activity.finished(id) ||
    props.streamStatus !== "connected" ||
    queuedGhosts.value.length ||
    voicePhase.value !== "idle" ||
    !messageInputRef.value?.idleAndEmpty ||
    !workspace.data.value ||
    workspace.isAssistant(id) ||
    workspace.archiveNote(id) ||
    workspace.data.value.runs.some((r) => r.conversation_id === id && r.status === "running")
  ) {
    return;
  }
  // The list and the open stream can receive a rename in either order.
  // Match the verdict to the actual reply, not the last metadata row.
  let seq: number | undefined;
  for (let i = messages.value.length - 1; i >= 0; i--) {
    const m = messages.value[i];
    if (m.conversation_id !== id) return;
    if (m.turn_end && seq === undefined) {
      if (!m.turn_end.wait_details?.archive_reason) return;
      seq = m.turn_end.sequence_id;
    }
    if (m.type === "agent") return m.sequence_id === seq ? m : undefined;
    if (m.type === "user" || m.type === "tool" || m.type === "error") return;
  }
});
const archiveOnLeave = ref(false);
watch(
  [() => props.conversationId, finishedChat],
  ([id, current], [previousId, previous]) => {
    if (!archiveOnLeave.value || !previous) return;
    if (id === previousId && current?.message_id === previous.message_id) return;
    archiveOnLeave.value = false;
    // A draft or new turn in the same chat withdraws the offer.
    if (id !== previousId) {
      void props.onArchiveConversation?.(previous.conversation_id, previous.sequence_id);
    }
  },
);
const proxyURL = computed(() => `https://${hostname}/`);
// On exe.dev hosts the welcome message advertises the proxy features; off
// exe.dev those don't apply, so show a shorter variant without proxy details.
const isExeDev = window.__SHELLEY_INIT__?.is_exe_dev ?? false;
const welcomeParts = computed(() =>
  t(isExeDev ? "welcomeMessage" : "welcomeMessageLocal").split(
    /(\{hostname\}|\{openSourceLink\}|\{customizeLink\}|\{docsLink\}|\{proxyLink\})/,
  ),
);

// The store hands back the same array until a conversation changes, so
// reopening one reuses its coalesced items instead of redoing the pass.
const coalescedByMessages = new WeakMap<
  Message[],
  { interruptedGeneration: number | undefined; items: CoalescedItem[] }
>();
const allCoalescedItems = computed(() => {
  const msgs = messages.value;
  const interruptedGeneration = conversationInterrupted.value
    ? props.currentConversation?.current_generation
    : undefined;
  const hit = coalescedByMessages.get(msgs);
  if (hit && hit.interruptedGeneration === interruptedGeneration) return hit.items;
  const items = perfWrap("chat.coalesceMessages", () =>
    coalesceMessages(msgs, interruptedGeneration),
  )();
  coalescedByMessages.set(msgs, { interruptedGeneration, items });
  return items;
});
// Reveal only the requested command when the current view hides tools.
const revealedSource = shallowRef<GraphSource>();
watch([() => props.conversationId, conversationViewMode], () => { revealedSource.value = undefined; });
const coalescedItems = computed(() => {
  const items = allCoalescedItems.value;
  const mode = conversationViewMode.value;
  if (mode === "all") return items;
  const source = revealedSource.value;
  return items.filter((item) =>
    item.type === "tool"
      ? (source?.toolUseId && item.toolUseId === source.toolUseId) ||
        (mode === "brief" && (isDeliveredUserMessage(item) || isSlackPost(item) || isFailedChatDelivery(item)))
      : !!item.message && (item.message.message_id === source?.id || isVisibleConversationMessage(item.message, mode)),
  );
});
const messageUserResolveTarget = computed(() => targetResolver(messages.value));
provide(messageUserContextKey, {
  reactions: computed(() =>
    messageUserEnabled.value
      ? collectReactions(allCoalescedItems.value, messageUserResolveTarget.value)
      : new Map(),
  ),
  resolveTarget: messageUserResolveTarget,
  jumpTo: jumpToMessage,
});
provide(
  slackDirectoryKey,
  computed((previous) => {
    const directory = slackDirectory(messages.value);
    return previous && sameSlackDirectory(previous, directory) ? previous : directory;
  }),
);
const visibleMessages = computed(() =>
  messages.value.filter((message) =>
    isVisibleConversationMessage(message, conversationViewMode.value),
  ),
);

function syncBtwFromStore(conversationId: string) {
  if (conversationId !== currentConversationId) return;
  const next = btwStore.list(conversationId);
  // list() builds a new array each call. Hydration lands right after every
  // open, and for the usual conversation without any it must not rebuild
  // the render model.
  if (next.length === 0 && btwExchanges.value.length === 0) return;
  btwExchanges.value = next;
}

watch(
  btwExchanges,
  (exchanges) => {
    for (const exchange of exchanges) {
      if (exchange.parent_conversation_id !== currentConversationId) continue;
      const summary = btwStore.claimSummary(exchange);
      if (summary) appendToComposer(summary.answer);
    }
  },
  { flush: "post" },
);

async function scrollToBtw(exchange: BtwExchange) {
  const anchor = btwAnchor(exchange.parent_pointer, coalescedItems.value);
  if (anchor.item?.message?.message_id) {
    revealChunkTarget({ messageId: anchor.item.message.message_id });
  } else if (anchor.item?.toolUseId) {
    revealChunkTarget({ toolUseId: anchor.item.toolUseId });
  }
  await nextTick();
  // A newly-created inline already in the visible tail does not need a
  // smooth scroll (which otherwise yanks the reader away from its position).
  const target = Array.from(document.querySelectorAll<HTMLElement>("[data-btw-exchange-id]")).find(
    (element) => element.dataset.btwExchangeId === exchange.exchange_id,
  );
  const scroller = messagesContainerRef.value;
  const alreadyAtTail =
    !!target &&
    !!scroller &&
    target.getBoundingClientRect().bottom <= scroller.getBoundingClientRect().bottom &&
    target.getBoundingClientRect().top >= scroller.getBoundingClientRect().top;
  if (!alreadyAtTail) scrollToBtwExchange(exchange.exchange_id);
}

function scrollToLatestBtw(): boolean {
  const latest = latestBtwExchange(btwExchanges.value);
  if (!latest) return false;
  void scrollToBtw(latest).then(() => focusBtwFollowUp(latest.exchange_id));
  return true;
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatMessageCount(count: number): string {
  return messageCountFormatter.format(count);
}

function loadSourceLabel(source: ConversationLoadSource | undefined): string {
  switch (source) {
    case "memory":
      return "Memory cache";
    case "indexeddb":
      return "IndexedDB cache";
    case "incremental":
      return "Cache + server tail";
    case "network":
      return "Network";
    default:
      return "Message cache";
  }
}

const loadingTitle = computed(() => {
  const progress = loadingProgress.value;
  switch (progress?.phase) {
    case "cache":
      return "Checking message cache…";
    case "parsing":
      return "Preparing conversation…";
    case "rendering":
      return progress.messages !== undefined
        ? `Rendering ${formatMessageCount(progress.messages)} messages…`
        : "Rendering conversation…";
    default:
      return "Loading conversation…";
  }
});

const loadingSubtitle = computed(() => {
  const progress = loadingProgress.value;
  const known = progress?.messages ?? lastKnownMessageCount.value;
  const knownText =
    known !== null && known !== undefined ? `${formatMessageCount(known)} messages` : "";
  if (!progress || progress.phase === "cache") {
    return knownText ? `${knownText} last time · checking IndexedDB` : "Checking IndexedDB";
  }
  if (progress.phase === "rendering") {
    const pieces = [loadSourceLabel(progress.source)];
    if (knownText) pieces.push(knownText);
    if (progress.bytesDownloaded > 0) pieces.push(formatBytes(progress.bytesDownloaded));
    return pieces.join(" · ");
  }
  const bytes =
    progress.bytesTotal && progress.bytesTotal > 0
      ? `${formatBytes(progress.bytesDownloaded)} of ${formatBytes(progress.bytesTotal)}`
      : `${formatBytes(progress.bytesDownloaded)} downloaded`;
  return knownText ? `${bytes} · ~${knownText} last time` : bytes;
});

// ---- Render model (porting renderMessages into structured data) ----
const timestampCache = new Map<string, { date: Date; minute: number; day: string } | null>();
const renderModel = computed<GenerationBlock[]>(perfWrap("chat.renderModel", buildRenderModel));
// A mid-history restructure (regenerated turn, compaction) renumbers chunks;
// re-anchor the tail-first floor to its key. See relocateTailFloor.
watch(renderModel, relocateTailFloor);
function buildRenderModel(): GenerationBlock[] {
  const msgs = messages.value;
  if (msgs.length === 0) return [];

  const currentGeneration = props.currentConversation?.current_generation || 1;
  const systemMessagesByGeneration = new Map<number, Message[]>();
  const modelsByGeneration = new Map<number, string>();
  // All distinct models a generation actually ran, in first-seen order, so the
  // ModelBar can show "Mixed" (with the list on hover) once /model switched the
  // model partway through a generation. The first entry is the starting model.
  const modelsUsedByGeneration = new Map<number, string[]>();
  const itemsByGeneration = new Map<number, CoalescedItem[]>();
  const generationSet = new Set<number>();
  const btwsByAnchor = btwExchangesByAnchor(btwExchanges.value, coalescedItems.value);

  msgs.forEach((message) => {
    generationSet.add(message.generation);
    if (
      conversationViewMode.value === "all" &&
      message.type === "system" &&
      !isDistillStatusMessage(message)
    ) {
      systemMessagesByGeneration.set(message.generation, [message]);
    }
    if (message.usage_data) {
      try {
        const usage =
          typeof message.usage_data === "string"
            ? JSON.parse(message.usage_data)
            : message.usage_data;
        if (usage?.model) {
          if (!modelsByGeneration.has(message.generation)) {
            modelsByGeneration.set(message.generation, usage.model);
          }
          const used = modelsUsedByGeneration.get(message.generation) || [];
          if (!used.includes(usage.model)) {
            used.push(usage.model);
            modelsUsedByGeneration.set(message.generation, used);
          }
        }
      } catch {
        /* ignore */
      }
    }
  });
  btwExchanges.value.forEach((exchange) => {
    generationSet.add(exchange.parent_pointer.generation);
  });

  coalescedItems.value.forEach((item) => {
    generationSet.add(item.generation);
    const existing = itemsByGeneration.get(item.generation) || [];
    existing.push(item);
    itemsByGeneration.set(item.generation, existing);
  });

  generationSet.add(currentGeneration);
  const generations = Array.from(generationSet).sort((a, b) => a - b);

  const tsState: { lastMin: number | null; lastDay: string | null; now: Date } = {
    lastMin: null,
    lastDay: null,
    now: new Date(),
  };

  const itemTime = (item: CoalescedItem): string | null => {
    if (item.type === "tool") return item.toolStartTime || null;
    return item.message?.created_at || null;
  };

  const TOKEN_MARKER_STEP = 10_000;
  const tokenState = { lastBucket: 0 };

  const contextSizeOf = (item: CoalescedItem): number | null => {
    if (item.type !== "message" || item.message?.type !== "agent") return null;
    const raw = item.message?.usage_data;
    if (!raw) return null;
    try {
      const usage = typeof raw === "string" ? JSON.parse(raw) : raw;
      const ctx =
        (usage?.input_tokens ?? 0) +
        (usage?.cache_creation_input_tokens ?? 0) +
        (usage?.cache_read_input_tokens ?? 0) +
        (usage?.output_tokens ?? 0);
      return ctx > 0 ? ctx : null;
    } catch {
      return null;
    }
  };

  const maybeTokenMarker = (item: CoalescedItem, keyPrefix: string): RenderNode | null => {
    const ctx = contextSizeOf(item);
    if (ctx === null) return null;
    const bucket = Math.floor(ctx / TOKEN_MARKER_STEP);
    if (bucket <= tokenState.lastBucket) return null;
    tokenState.lastBucket = bucket;
    const label = `${Math.round(ctx / 1000)}k tokens`;
    return { kind: "token-marker", key: `tok-${keyPrefix}`, label, ctx };
  };

  const appendTimestamp = (sink: RenderNode[], iso: string | null, keyPrefix: string): void => {
    if (!iso) return;
    let timestamp = timestampCache.get(iso);
    if (timestamp === undefined) {
      const date = new Date(iso);
      timestamp = isNaN(date.getTime())
        ? null
        : {
            date,
            minute: Math.floor(date.getTime() / 60_000),
            day: date.toDateString(),
          };
      timestampCache.set(iso, timestamp);
    }
    if (!timestamp) return;
    if (tsState.lastMin === timestamp.minute && tsState.lastDay === timestamp.day) return;
    const showDay = tsState.lastDay !== timestamp.day;
    tsState.lastMin = timestamp.minute;
    tsState.lastDay = timestamp.day;
    if (showDay) {
      sink.push({
        kind: "day-separator",
        key: `ts-day-${keyPrefix}`,
        label: formatDay(timestamp.date, tsState.now),
      });
    }
    sink.push({ kind: "timestamp", key: `ts-${keyPrefix}`, createdAt: iso });
  };

  const blocks: GenerationBlock[] = [];

  generations.forEach((generation, generationIndex) => {
    const items = itemsByGeneration.get(generation) || [];
    tokenState.lastBucket = 0;

    const sectionNodes: RenderNode[] = [];
    const generationStartBtws = btwsByAnchor.get(btwGenerationStartAnchorKey(generation));
    if (generationStartBtws?.length) {
      sectionNodes.push({
        kind: "btw",
        key: `btw-${btwGenerationStartAnchorKey(generation)}`,
        exchanges: generationStartBtws,
      });
    }
    const appendBtws = (sink: RenderNode[], item: CoalescedItem) => {
      const exchanges = btwsByAnchor.get(item.anchorKey);
      if (exchanges?.length) {
        sink.push({
          kind: "btw",
          key: `btw-${item.anchorKey}`,
          exchanges,
        });
      }
    };

    const renderItemInto = (sink: RenderNode[], item: CoalescedItem, index: number) => {
      appendTimestamp(
        sink,
        itemTime(item),
        item.message?.message_id || item.toolUseId || `g${generation}-i${index}`,
      );
      if (item.type === "message" && item.message) {
        sink.push({
          kind: "message",
          key: item.message.message_id,
          item,
        });
        appendBtws(sink, item);
        if (!(hasOlder.value && generationIndex === 0)) {
          const tokNode = maybeTokenMarker(
            item,
            item.message.message_id || `g${generation}-i${index}`,
          );
          if (tokNode) sink.push(tokNode);
        }
      } else if (item.type === "tool") {
        sink.push({
          kind: "tool-call",
          key: item.toolUseId || `tool-${generation}-${item.toolName || "unknown"}-${index}`,
          item,
        });
        appendBtws(sink, item);
      }
    };

    let i = 0;
    while (i < items.length) {
      if (items[i].carried) {
        const start = i;
        const band: RenderNode[] = [];
        const tsSnapshot = { ...tsState };
        let count = 0;
        while (i < items.length && items[i].carried) {
          renderItemInto(band, items[i], i);
          if (items[i].type === "message") count++;
          i++;
        }
        tsState.lastMin = tsSnapshot.lastMin;
        tsState.lastDay = tsSnapshot.lastDay;
        sectionNodes.push({
          kind: "carried-band",
          key: `carried-band-${generation}-${start}`,
          count,
          children: band,
        });
        continue;
      }
      renderItemInto(sectionNodes, items[i], i);
      i++;
    }

    blocks.push({
      generation,
      divider:
        generationIndex > 0
          ? { from: generations[generationIndex - 1], to: generation }
          : undefined,
      sectionClass: `generation-section${generation < currentGeneration ? " generation-section-previous" : ""}`,
      modelBar: {
        key: `model-bar-${generation}`,
        model: modelsByGeneration.get(generation) || props.currentConversation?.model,
        modelsUsed: modelsUsedByGeneration.get(generation) || [],
      },
      systemPrompts: (systemMessagesByGeneration.get(generation) || []).map((m) => ({
        key: `system-prompt-${m.message_id}`,
        message: m,
      })),
      chunks: chunkRenderNodes(sectionNodes, generation),
    });
  });

  // The trailing chunks — where following, streaming, and most reading happen —
  // render live (no content-visibility). A chunk booked at its
  // contain-intrinsic-size estimate can be thousands of pixels off until real
  // layout corrects it (WebKit clamps scrollTop when that happens, see the
  // .messages-chunk comment in styles.css); live chunks have real heights from
  // birth, so the follow path never does math on estimates. Older chunks flip
  // back to content-visibility:auto as they leave the window, keeping their
  // real laid-out size via contain-intrinsic-size:auto's last-remembered-size.
  let remaining = LIVE_TAIL_CHUNKS;
  for (let b = blocks.length - 1; b >= 0 && remaining > 0; b--) {
    const chunks = blocks[b].chunks;
    for (let c = chunks.length - 1; c >= 0 && remaining > 0; c--) {
      chunks[c].live = true;
      remaining--;
    }
  }

  // Conversation-wide chunk numbering for tail-first mounting (chunkMount.ts).
  let globalIndex = 0;
  for (const block of blocks) {
    for (const chunk of block.chunks) chunk.globalIndex = globalIndex++;
  }

  return blocks;
}

// Wrap consecutive render nodes into fixed-size chunks. Each chunk gets
// content-visibility:auto (see .messages-chunk in styles.css) so WebKit can
// skip layout/paint for off-screen chunks without paying per-frame containment
// bookkeeping for one giant always-visible box (which cost 150-200ms per
// composite while typing) or for thousands of per-row boxes (which made every
// frame re-check thousands of viewport-relevancy candidates).
//
// Chunk keys reuse the first node's key: appending messages only ever touches
// the last chunk, so earlier chunk elements (and their laid-out sizes,
// remembered via contain-intrinsic-size:auto) stay stable.
const RENDER_CHUNK_SIZE = 50;
// How many trailing chunks render live (see buildRenderModel), i.e. the last
// LIVE_TAIL_CHUNKS * RENDER_CHUNK_SIZE rows. One would suffice for the follow
// math (only the newborn tail chunk is ever booked at its estimate); a few
// more keep recent history estimate-free for near-bottom scrolling at
// negligible cost (measured on real Safari 26.4, 17k-message conversation:
// see the commit message).
const LIVE_TAIL_CHUNKS = 5;
// Read once per component: the override is set by an init script before the
// app boots, and re-reading localStorage on every model rebuild is waste.
const renderChunkSize = tailFirstTestOverrides().chunkSize ?? RENDER_CHUNK_SIZE;
const generationChunkAnchors = new Map<number, string>();
function chunkRenderNodes(nodes: RenderNode[], generation: number): RenderChunk[] {
  const chunks: RenderChunk[] = [];
  if (nodes.length === 0) return chunks;
  const anchorKey = generationChunkAnchors.get(generation);
  let anchorIdx = anchorKey ? nodes.findIndex((n) => n.key === anchorKey) : -1;
  if (anchorIdx < 0) {
    let stableIdx = -1;
    for (let j = nodes.length - 1; j >= 0; j--) {
      if (nodes[j].kind === "message") {
        stableIdx = j;
        break;
      }
    }
    anchorIdx = stableIdx >= 0 ? stableIdx : nodes.length - 1;
    generationChunkAnchors.set(generation, nodes[anchorIdx].key);
  }
  const headChunks: RenderChunk[] = [];
  for (let end = anchorIdx; end > 0; end -= renderChunkSize) {
    const start = Math.max(0, end - renderChunkSize);
    const slice = nodes.slice(start, end);
    headChunks.push({ key: `chunk-head-${slice[slice.length - 1].key}`, nodes: slice, globalIndex: 0 });
  }
  headChunks.reverse();
  chunks.push(...headChunks);
  for (let i = anchorIdx; i < nodes.length; i += renderChunkSize) {
    const slice = nodes.slice(i, i + renderChunkSize);
    chunks.push({ key: `chunk-${slice[0].key}`, nodes: slice, globalIndex: 0 });
  }
  return chunks;
}

const showStreamingPreview = computed(
  () => conversationViewMode.value === "all" && !!streamingText.value && agentWorking.value,
);

const showStreamingThinking = computed(
  () => conversationViewMode.value === "all" && !!streamingThinking.value && agentWorking.value,
);

// ---- scroll ----
const MAX_SCROLL_OFFSET = 0x7fffffff;
function observedBottomScrollTop(listHeight: number, containerHeight: number): number {
  return Math.max(0, listHeight - containerHeight);
}
const BOTTOM_PIN_SCROLL_RELEASE_DELTA = 128;
// The bottom sentinel's IntersectionObserver rootMargin, which the observer
// below is built from. An upward scroll larger than this cannot be one of the
// sub-margin layout clamps that handleScroll must ignore: it necessarily takes
// the sentinel out of the near-bottom zone.
const BOTTOM_SENTINEL_MARGIN_PX = 100;
// How long a clamp bookkeeping entry stays valid. A layout clamp and its
// scroll event land within a rendering update or two of each other; anything
// older is stale and must not affect genuine gestures.
const CLAMP_MISREAD_UNDO_WINDOW_MS = 250;
// Conversation-list selection means "show me the latest". Large transcripts
// keep hydrating syntax highlighting and diff widgets after the first bottom
// paint, so keep following explicit selection until a real user or navigation
// gesture moves away.
let followExplicitSelectionToBottom = false;
let suppressExplicitSelectionClamp = false;
let scrollPointerActive = false;
let touchScrolling = false;
// When the current touch began, the offset it found, and whether it has moved
// the list since; and when the user last scrolled up on purpose (not
// inferred). Times are performance.now(), comparable with an
// IntersectionObserver entry's.
let touchStartedAt = -Infinity;
let touchStartScrollTop = 0;
let touchMoved = false;
let userScrolledUpAt = -Infinity;
// Whether a pointer or touch press on the list is down, whether a touch
// made it, the offset it found, whether the list scrolled during it,
// lastScrollGestureAt from before it began, and the time the press stamped
// there. A press that ends without scrolling was a tap or click, not a
// scroll gesture.
let pressActive = false;
let pressTouch = false;
let pressStartScrollTop = 0;
let pressScrolled = false;
let gestureAtBeforePress = -Infinity;
let pressGestureAt = -Infinity;
// The pointer whose press on the list scrollPointerActive tracks (null for a
// touch whose pointerdown never reached the list). Other pointers' releases
// are not its end.
let scrollPointerId: number | null = null;
let bottomPinFrame: number | null = null;
let bottomPinActive = false;

function stopBottomPin() {
  bottomPinActive = false;
  if (bottomPinFrame !== null) cancelAnimationFrame(bottomPinFrame);
  bottomPinFrame = null;
}

function clearPendingRestorationScroll() {
  pendingBareRestorationScroll = false;
  if (restorationConfirmationFrame !== null) {
    cancelAnimationFrame(restorationConfirmationFrame);
    restorationConfirmationFrame = null;
  }
}

function stopSavedBottomRestoration() {
  savedBottomRestoration = null;
  clearPendingRestorationScroll();
}

function markUserScrolledUp() {
  pendingScroll = undefined;
  stopBottomPin();
  followExplicitSelectionToBottom = false;
  suppressExplicitSelectionClamp = false;
  stopSavedBottomRestoration();
  userScrolled = true;
  userScrolledUpAt = performance.now();
  atBottom = false;
  showScrollToBottom.value = true;
}

function inferUserScrolledUp() {
  stopBottomPin();
  followExplicitSelectionToBottom = false;
  suppressExplicitSelectionClamp = false;
  if (savedBottomRestoration === "following") pendingBareRestorationScroll = true;
  userScrolled = true;
  atBottom = false;
  showScrollToBottom.value = true;
}

function releaseBottomPinForUser() {
  if (!bottomPinActive && !followExplicitSelectionToBottom && savedBottomRestoration === null)
    return;
  markUserScrolledUp();
}

function handleBottomPinWheel(e: WheelEvent) {
  if (e.deltaY < 0) {
    lastScrollGestureAt = performance.now();
    releaseBottomPinForUser();
  }
}

function handleBottomPinTouch(e: TouchEvent) {
  // The touch's pointerdown, which comes first, has begun its press.
  if (!scrollPointerActive) {
    beginPress(true);
    scrollPointerId = null;
  }
  watchOrphanedTouch(e.target);
  touchScrolling = true;
  touchStartedAt = performance.now();
  touchMoved = false;
  stampPress();
  // Start from the actual offset, not a rounded/clamped auto-follow target.
  const container = messagesContainerRef.value;
  if (container) lastObservedScrollTop = touchStartScrollTop = container.scrollTop;
}

// A touch's end goes to the element it started on even after that element
// leaves the list, and from there it never reaches the list. Catch it
// there, or the touch would never end. Another finger still down in the
// list keeps it going; its own end will reach the list.
function watchOrphanedTouch(target: EventTarget | null) {
  if (!(target instanceof Node) || target === messagesContainerRef.value) return;
  const done = new AbortController();
  const options = { signal: done.signal, passive: true };
  const ended = (handle: () => void) => (e: Event) => {
    done.abort();
    const container = messagesContainerRef.value;
    // Still in the list, the event goes on to the list's own handlers.
    if (!container || container.contains(target)) return;
    const held = Array.from((e as TouchEvent).touches ?? []).some(
      (touch) => touch.target instanceof Node && container.contains(touch.target),
    );
    if (!held) handle();
  };
  target.addEventListener("touchend", ended(handleScrollTouchEnd), options);
  target.addEventListener("touchcancel", ended(handleScrollTouchCancel), options);
}

function handleScrollPointerDown(e: PointerEvent) {
  beginPress(e.pointerType === "touch");
  stampPress();
  scrollPointerId = e.pointerId;
}

function stampPress() {
  lastScrollGestureAt = pressGestureAt = performance.now();
  scrollPointerActive = true;
  stopBottomPin();
}

function handleScrollPointerUp(e: PointerEvent) {
  if (!scrollPointerActive || e.pointerId !== scrollPointerId) return;
  scrollPointerActive = false;
  // A touch's press ends at its touchend, which takes a last queued scroll
  // into account first.
  if (!pressTouch || !touchScrolling) endPress();
}

// A cancelled pointer or touch was no tap. A touch's pointercancel hands off
// to a native pan whose first scroll is still to come.
function handleScrollPointerCancel(e: PointerEvent) {
  if (e.pointerId !== scrollPointerId) return;
  scrollPointerActive = false;
  pressActive = false;
}

function handleScrollTouchCancel() {
  if (!touchScrolling) return;
  if (pressTouch) pressActive = false;
  handleScrollTouchEnd();
}

// A new press replaces one whose end never came.
function beginPress(touch: boolean) {
  pressActive = true;
  pressTouch = touch;
  pressStartScrollTop = messagesContainerRef.value?.scrollTop ?? 0;
  pressScrolled = false;
  gestureAtBeforePress = lastScrollGestureAt;
}

// What a tap or click does can shrink the list at the bottom (closing a
// view's consent bar, collapsing a card), and the clamp's scroll event can
// outrun the ResizeObserver. Forget the press as a gesture so the observer
// can still undo that misread, or following would stop with the reader
// sitting at the bottom.
function endPress() {
  if (!pressActive) return;
  pressActive = false;
  // The press's last scroll event may still be queued.
  const offset = messagesContainerRef.value?.scrollTop ?? pressStartScrollTop;
  if (pressScrolled || offset !== pressStartScrollTop) return;
  // Only the press's own stamp: a wheel or key gesture since then stands.
  if (lastScrollGestureAt === pressGestureAt) lastScrollGestureAt = gestureAtBeforePress;
}

// Native touch panning fires pointercancel before the gesture's scroll events.
// Keep touch state until touchend/touchcancel, not just until pointercancel.
function userScrollGestureActive() {
  return touchScrolling || scrollPointerActive;
}

function handleScrollTouchEnd() {
  if (!touchScrolling) return;
  // Account for a final movement even if its scroll event is still queued.
  handleScroll();
  touchScrolling = false;
  // A mouse or pen press that began since then is not the touch's to end.
  if (pressTouch) {
    scrollPointerActive = false;
    endPress();
  }
  if (!userScrolled && !loadingFlag && !catchingUp && pendingScroll === undefined) {
    scrollToBottom();
  }
}

function scrollToBottom() {
  const container = messagesContainerRef.value;
  if (!container) return;
  // Returning to bottom supersedes even a touch whose end event was lost.
  touchScrolling = false;
  stopBottomPin();
  userScrolled = false;
  showScrollToBottom.value = false;
  if (followExplicitSelectionToBottom) {
    atBottom = true;
    saveScroll(container.scrollTop);
  }
  let framesRemaining = 120;
  bottomPinActive = true;
  const step = () => {
    const el = messagesContainerRef.value;
    if (!el || userScrolled || framesRemaining-- <= 0) {
      stopBottomPin();
      return;
    }
    const bottomScrollTop =
      lastListHeight > 0 && lastContainerHeight > 0
        ? observedBottomScrollTop(lastListHeight, lastContainerHeight)
        : null;
    el.scrollTop = bottomScrollTop ?? MAX_SCROLL_OFFSET;
    if (bottomScrollTop !== null) lastObservedScrollTop = bottomScrollTop;
    if (!bottomPinActive) return;
    bottomPinFrame = requestAnimationFrame(step);
  };
  step();
}

function handleScrollToBottomClick() {
  replaceLocationFragment("");
  scrollToBottomForUser();
}

// Asked for the bottom, the reader is there as far as saving goes, without
// waiting for the observer to confirm it. Leaving in between would otherwise
// save the pixel offset the pin is passing through, which a reload's lazy
// layout doesn't honor, and come back with follow disarmed.
function scrollToBottomForUser() {
  atBottom = true;
  scrollToBottom();
}

function handleRunningWorkToggle() {
  if (!atBottom || userScrolled) return;
  nextTick(scrollToBottom);
}

function requestCurrentConversationBottom() {
  followExplicitSelectionToBottom = true;
  suppressExplicitSelectionClamp = pendingScroll !== undefined;
  pendingScroll = null;
  userScrolled = false;
  atBottom = true;
  showScrollToBottom.value = false;
  nextTick(() => {
    // A same-row selection may interrupt an in-flight numeric restoration.
    // Consume that override here even when no message/load watcher will run.
    if (pendingScroll === null) pendingScroll = undefined;
    scrollToBottom();
  });
}

function syncFromStore(focusedId: string) {
  const rec = messageStore.peek(focusedId);
  if (focusedId !== currentConversationId) return;
  if (!rec) return;
  perfCount("chat.syncFromStore");
  messages.value = rec.messages;
  hasOlder.value = messageStore.hasOlderMessages(focusedId);
  if (rec.messages.length > 0 || rec.hasFullHistory) {
    lastKnownMessageCount.value = rec.messages.length;
    saveMsgCount(rec.messages.length);
  }
  contextWindowSize.value = rec.contextWindowSize;
  if (props.onConversationUpdate && rec.conversation) {
    props.onConversationUpdate(rec.conversation);
  }
}

function syncTransientFromStore(focusedId: string) {
  const tr = messageStore.getTransient(focusedId);
  if (focusedId !== currentConversationId) return;
  perfCount("chat.syncTransient");
  toolProgress.value = tr.toolProgress;
  streamingText.value = tr.streamingText;
  streamingThinking.value = tr.streamingThinking;
  agentWorking.value = tr.agentWorking;
}

const LARGE_LOAD_STATUS_MESSAGES = 100;
const LOAD_DETAIL_DELAY_MS = 300;
const messageCountFormatter = new Intl.NumberFormat();

interface ConversationLoadTiming {
  startedAt: number;
  hydrateMs: number;
  fetchMs: number;
  renderMs: number;
}

function clearConversationLoading(): void {
  loadingFlag = false;
  loading.value = false;
  renderingConversation.value = false;
  if (loadingProgressDelay) {
    clearTimeout(loadingProgressDelay);
    loadingProgressDelay = null;
  }
  showLoadingProgressUI.value = false;
  loadingProgress.value = null;
}

function beginConversationLoading(focusedId: string): void {
  if (!loading.value) return;
  loadingFlag = true;
  renderingConversation.value = false;
  const knownCount = loadMsgCount();
  lastKnownMessageCount.value = knownCount;
  loadingProgress.value = {
    phase: "cache",
    bytesDownloaded: 0,
    messages: knownCount ?? undefined,
  };
  showLoadingProgressUI.value = (knownCount ?? 0) >= LARGE_LOAD_STATUS_MESSAGES;
  if (!showLoadingProgressUI.value) {
    if (loadingProgressDelay) clearTimeout(loadingProgressDelay);
    loadingProgressDelay = window.setTimeout(() => {
      if (focusedId === currentConversationId && loading.value) {
        showLoadingProgressUI.value = true;
      }
    }, LOAD_DETAIL_DELAY_MS);
  }
}

/** Keep the already-painted status overlay through Vue's DOM patch and one
 * browser paint. The timeout only bounds browsers/background tabs that stop
 * delivering animation frames. */
function waitForConversationPaint(): Promise<void> {
  if (document.visibilityState === "hidden") return Promise.resolve();
  return new Promise((resolve) => {
    let settled = false;
    const finish = () => {
      if (settled) return;
      settled = true;
      window.clearTimeout(timer);
      resolve();
    };
    const timer = window.setTimeout(finish, 250);
    requestAnimationFrame(() => requestAnimationFrame(finish));
  });
}

type CachedConversationRecord = NonNullable<ReturnType<typeof messageStore.peek>>;


const loadingOlder = ref(false);
let olderPageFailed = false;
const olderPageError = ref<string | null>(null);
let pendingReadingAnchor: ReadingAnchor | null = null;
let navigationLoad: { id: string; promise: Promise<boolean>; preserveAnchor: boolean } | null = null;

function hasAnchorInMessages(list: Message[], anchor: ReadingAnchor): boolean {
  if (anchor.messageId) return list.some((m) => m.message_id === anchor.messageId);
  if (anchor.toolUseId) return list.some((m) => !!m.llm_data?.includes(anchor.toolUseId!));
  return false;
}

function ensureNavigationHistory(preserveAnchor = true): Promise<boolean> {
  const id = currentConversationId;
  if (!id || !messageStore.hasOlderMessages(id)) return Promise.resolve(true);
  if (navigationLoad?.id === id) {
    if (!preserveAnchor) navigationLoad.preserveAnchor = false;
    return navigationLoad.promise;
  }
  const entry = { id, promise: null as unknown as Promise<boolean>, preserveAnchor };
  const promise = api.getConversationWithProgress(id).then(async (response) => {
    if (navigationLoad !== entry || id !== currentConversationId) return false;
    olderPageFailed = false;
    olderPageError.value = null;
    const container = messagesContainerRef.value;
    if (!entry.preserveAnchor) markUserScrolledUp();
    const anchor = entry.preserveAnchor && container && !atBottom ? readingAnchor(container) : null;
    messageStore.applyFullHistory(id, response);
    syncFromStore(id);
    primeTailFirstMount();
    await nextTick();
    if (
      entry.preserveAnchor &&
      anchor &&
      container &&
      container === messagesContainerRef.value &&
      id === currentConversationId
    ) {
      await restoreAnchor(container, anchor);
      lastObservedScrollTop = container.scrollTop;
    }
    return id === currentConversationId;
  }).catch((err) => {
    if (navigationLoad === entry && id === currentConversationId) olderPageError.value = String(err);
    return false;
  }).finally(() => {
    if (navigationLoad === entry) {
      navigationLoad = null;
    }
  });
  entry.promise = promise;
  navigationLoad = entry;
  return promise;
}

function loadOlderIfNearTop() {
  if (
    topSentinelNear &&
    hasOlder.value &&
    !loadingOlder.value &&
    !loading.value &&
    !olderPageFailed &&
    navigationLoad?.id !== currentConversationId
  ) {
    void loadOlder();
  }
}

async function loadOlder() {
  const id = currentConversationId;
  const container = messagesContainerRef.value;
  if (!id || !container || loadingOlder.value || navigationLoad?.id === id) return;
  olderPageFailed = false;
  loadingOlder.value = true;
  try {
    await messageStore.loadOlderMessages(id);
    if (id === currentConversationId) olderPageError.value = null;
    if (
      container !== messagesContainerRef.value ||
      id !== currentConversationId ||
      navigationLoad?.id === id
    ) return;
    if (atBottom || bottomPinActive) {
      syncFromStore(id);
      await nextTick();
      if (container === messagesContainerRef.value && id === currentConversationId && (atBottom || bottomPinActive)) {
        scrollToBottom();
      }
      return;
    }
    const anchor = readingAnchor(container);
    markUserScrolledUp();
    syncFromStore(id);
    await nextTick();
    if (anchor && !atBottom && !bottomPinActive) await restoreAnchor(container, anchor);
    lastObservedScrollTop = container.scrollTop;
    const prefetchMargin = Math.max(2400, container.clientHeight * 3);
    if (
      !olderPageFailed &&
      hasOlder.value &&
      container === messagesContainerRef.value &&
      id === currentConversationId &&
      navigationLoad?.id !== id &&
      container.scrollTop < prefetchMargin
    ) {
      queueMicrotask(() => {
        if (
          id === currentConversationId &&
          !loadingOlder.value &&
          navigationLoad?.id !== id &&
          hasOlder.value
        ) {
          void loadOlder();
        }
      });
    }
  } catch (err) {
    if (id === currentConversationId) {
      olderPageFailed = true;
      olderPageError.value = String(err);
    }
  } finally {
    if (id === currentConversationId) loadingOlder.value = false;
  }
  if (id === currentConversationId) loadOlderIfNearTop();
}

function applyConversationRecord(cached: CachedConversationRecord): void {
  messages.value = cached.messages;
  hasOlder.value = !!currentConversationId && messageStore.hasOlderMessages(currentConversationId);
  lastKnownMessageCount.value = cached.messages.length;
  saveMsgCount(cached.messages.length);
  contextWindowSize.value = cached.contextWindowSize;
  if (props.onConversationUpdate && cached.conversation) {
    props.onConversationUpdate(cached.conversation);
  }
}

/** Paint usable cached history before a tail/full refresh. The refresh remains
 * part of the same measured load, but can no longer strand the cache behind an
 * overlay if the network stalls. */
async function revealCachedConversation(
  focusedId: string,
  loadEpoch: number,
  source: ConversationLoadSource,
  timing: ConversationLoadTiming,
  cached: CachedConversationRecord,
): Promise<void> {
  if (!loading.value) return;
  if (focusedId !== currentConversationId || loadEpoch !== conversationLoadEpoch) return;

  applyConversationRecord(cached);
  primeTailFirstMount();
  renderingConversation.value = true;
  if (cached.messages.length >= LARGE_LOAD_STATUS_MESSAGES) {
    showLoadingProgressUI.value = true;
  }
  loadingProgress.value = {
    phase: "rendering",
    bytesDownloaded: 0,
    messages: cached.messages.length,
    source,
  };

  const renderStarted = performance.now();
  await nextTick();
  await waitForConversationPaint();
  if (focusedId !== currentConversationId || loadEpoch !== conversationLoadEpoch) return;
  timing.renderMs += performance.now() - renderStarted;
  clearConversationLoading();
}

async function finishConversationLoad(
  focusedId: string,
  loadEpoch: number,
  source: ConversationLoadSource,
  timing: ConversationLoadTiming,
  cached: CachedConversationRecord,
  bytes: number,
): Promise<void> {
  if (focusedId !== currentConversationId || loadEpoch !== conversationLoadEpoch) return;

  olderPageError.value = null;
  applyConversationRecord(cached);
  primeTailFirstMount();

  const renderStarted = performance.now();
  if (loading.value) {
    renderingConversation.value = true;
    if (cached.messages.length >= LARGE_LOAD_STATUS_MESSAGES) {
      showLoadingProgressUI.value = true;
    }
    loadingProgress.value = {
      phase: "rendering",
      bytesDownloaded: bytes,
      messages: cached.messages.length,
      source,
    };
  }

  await nextTick();
  await waitForConversationPaint();
  if (focusedId !== currentConversationId || loadEpoch !== conversationLoadEpoch) return;

  const renderMs = timing.renderMs + (performance.now() - renderStarted);
  const totalMs = performance.now() - timing.startedAt;
  clearConversationLoading();
  perfRecordConversationLoad({
    conversationId: focusedId,
    source,
    messages: cached.messages.length,
    bytes,
    hydrateMs: timing.hydrateMs,
    fetchMs: timing.fetchMs,
    renderMs,
    totalMs,
  });
}

async function loadMessages(focusedId: string) {
  const loadEpoch = ++conversationLoadEpoch;
  const isCurrent = () =>
    focusedId === currentConversationId && loadEpoch === conversationLoadEpoch;
  // Capture the server-resolved state before hydration publishes older cached
  // metadata through syncFromStore. Archived conversations have no live list
  // entry to correct that metadata or seed their known message tail.
  const isArchived =
    !!props.currentConversation?.archived &&
    props.currentConversation.conversation_id === focusedId;
  const timing: ConversationLoadTiming = {
    startedAt: performance.now(),
    hydrateMs: 0,
    fetchMs: 0,
    renderMs: 0,
  };
  beginConversationLoading(focusedId);

  // Drafts never have server-side messages; skip the network load entirely so
  // a stalled fetch can't strand the loading spinner. The switch watcher
  // already renders the empty composer for drafts, but guard here too in case
  // loadMessages is reached via another path. Match the draft flag to this id
  // so a stale currentConversation can't suppress a real load.
  if (
    props.currentConversation?.is_draft &&
    props.currentConversation.conversation_id === focusedId
  ) {
    clearConversationLoading();
    return;
  }


  const wasHydrated = messageStore.isHydrated(focusedId);
  const hadHotMessages = (messageStore.peek(focusedId)?.messages.length ?? 0) > 0;
  if (!wasHydrated) {
    const hydrateStarted = performance.now();
    await messageStore.hydrate(focusedId);
    timing.hydrateMs = performance.now() - hydrateStarted;
  }
  if (!isCurrent()) return;

  let cached = messageStore.peek(focusedId);
  if (cached) {
    applyConversationRecord(cached);
    primeTailFirstMount();
  } else {
    messages.value = [];
    hasOlder.value = false;
  }

  const cacheIsComplete =
    !!cached &&
    cached.hasFullHistory &&
    (cached.maxSequenceIdKnown <= 0 || cached.maxSequenceId >= cached.maxSequenceIdKnown);
  // Always confirm archived history with the server, even if the cache looks complete.
  if (cacheIsComplete && !cached!.needsRefresh && !isArchived) {
    cacheDiag("hit", "load.served_from_cache", {
      conversation_id: focusedId,
      messages: cached!.messages.length,
    });
    await finishConversationLoad(
      focusedId,
      loadEpoch,
      wasHydrated || hadHotMessages ? "memory" : "indexeddb",
      timing,
      cached!,
      0,
    );
    return;
  }

  // A saved pixel offset needs the full transcript. A reading anchor only
  // needs it when the target is outside the loaded window.
  const legacyNumericRestore = pendingScroll != null && !pendingReadingAnchor;
  if (!cached?.hasFullHistory && !legacyNumericRestore) {
    const started = performance.now();
    const inMemory =
      !isArchived && cached && !cached.needsRefresh &&
      cached.maxSequenceId >= cached.maxSequenceIdKnown && messageStore.hasOlderMessages(focusedId);
    try {
      cached = await messageStore.loadConversationWindow(focusedId, isArchived);
      if (!isCurrent()) return;
      timing.fetchMs += performance.now() - started;
      if (
        !pendingReadingAnchor ||
        !messageStore.hasOlderMessages(focusedId) ||
        hasAnchorInMessages(cached.messages, pendingReadingAnchor)
      ) {
        await finishConversationLoad(focusedId, loadEpoch, inMemory ? "memory" : "network", timing, cached, 0);
        return;
      }
    } catch (err) {
      if (!isCurrent()) return;
      olderPageError.value = err instanceof Error ? err.message : "Failed to load messages";
      clearConversationLoading();
      return;
    }
  }

  if (cached?.hasFullHistory && cached.messages.length > 0) {
    await revealCachedConversation(
      focusedId,
      loadEpoch,
      wasHydrated || hadHotMessages ? "memory" : "indexeddb",
      timing,
      cached,
    );
    if (!isCurrent()) return;
  }

  // Incremental path: the cache holds a complete contiguous history, we just
  // don't know whether the server has grown past it (stream reconnect, or the
  // list's known-max is ahead of us). Ask only for the tail — a few hundred
  // bytes instead of re-downloading the whole conversation.
  if (cached && cached.hasFullHistory && cached.messages.length > 0) {
    const fromSeq = cached.maxSequenceId;
    const fetchStarted = performance.now();
    let fetchComplete = false;
    try {
      const tail = await api.getConversationSince(focusedId, fromSeq);
      timing.fetchMs += performance.now() - fetchStarted;
      fetchComplete = true;
      if (!isCurrent()) return;
      messageStore.applyIncrementalTail(focusedId, tail, fromSeq);
      cached = messageStore.peek(focusedId);
      if (!cached) throw new Error("conversation cache vanished after incremental refresh");
      if (props.onConversationUpdate && tail.conversation) {
        props.onConversationUpdate(tail.conversation);
      }
      await finishConversationLoad(focusedId, loadEpoch, "incremental", timing, cached, 0);
      return;
    } catch (err) {
      if (!fetchComplete) timing.fetchMs += performance.now() - fetchStarted;
      cacheDiag(
        "fail",
        "refresh.incremental_failed",
        { conversation_id: focusedId, error: String(err) },
        focusedId,
      );
      if (!isCurrent()) return;
    }
  }

  cacheDiag("info", "load.full_rest", {
    conversation_id: focusedId,
    reason: !cached
      ? "cold"
      : !cached.hasFullHistory
        ? "partial-history"
        : cached.needsRefresh
          ? "reconnect"
          : "server-ahead",
    cached_messages: cached?.messages.length ?? 0,
    cached_max: cached?.maxSequenceId ?? -1,
    known_max: cached?.maxSequenceIdKnown ?? 0,
  });

  try {
    loadingFlag = loading.value;
    error.value = null;
    let downloadedBytes = 0;
    if (loading.value) {
      loadingProgress.value = {
        phase: "downloading",
        bytesDownloaded: 0,
        messages: lastKnownMessageCount.value ?? undefined,
        source: "network",
      };
    }

    const fetchStarted = performance.now();
    const response = await api.getConversationWithProgress(focusedId, (progress) => {
      downloadedBytes = progress.bytesDownloaded;
      if (!isCurrent() || !loading.value) return;
      loadingProgress.value = {
        ...progress,
        messages: lastKnownMessageCount.value ?? undefined,
        source: "network",
      };
    });
    timing.fetchMs += performance.now() - fetchStarted;
    if (!isCurrent()) return;

    // applyFullHistory is non-regressing: a REST snapshot can be STALE relative
    // to the live /api/stream2 feed, so render from the store after its merge.
    messageStore.applyFullHistory(focusedId, response);
    cached = messageStore.peek(focusedId);
    if (!cached) throw new Error("conversation cache missing after full load");
    if (response.context_window_size !== undefined) {
      contextWindowSize.value = response.context_window_size;
    }
    if (props.onConversationUpdate && response.conversation) {
      props.onConversationUpdate(response.conversation);
    }
    await finishConversationLoad(focusedId, loadEpoch, "network", timing, cached, downloadedBytes);
  } catch (err) {
    if (!isCurrent()) return;
    console.error("Failed to load messages:", err);
    error.value = err instanceof ApiError ? err.message : "Failed to load messages";
    clearConversationLoading();
  }
}

// ---- sending / actions ----
const pendingQueuedMessages: {
  conversationId: string;
  text: string;
  controller: AbortController;
}[] = [];

// Commands would silently drop skill chips.
function rejectSkillsOnCommand(message: string, skills: string[]) {
  const t = message.trim();
  if (skills.length === 0 || !(t.startsWith("/") || t.startsWith("!"))) return;
  const err = new Error("Skills can only be attached to a plain message.");
  error.value = err.message;
  throw err;
}

async function queueMessage(message: string, skills: string[] = [], keepFoundSecrets = false) {
  const command = message.trim().split(" ", 1)[0];
  if (command === SLASH_COMMANDS.TAG.command || command === SLASH_COMMANDS.RENAME.command) {
    await sendMessage(message, skills, keepFoundSecrets);
    return;
  }
  const id = props.conversationId;
  if (!id) return;
  // The composer's text: it consumes the conversation's saved text, which the
  // send clears. Saving "" too could erase text another device saved since.
  if (id === draftConvId) draftAutosave.cancel();
  const consumed = consumeDraft(id);
  // MessageInput emptied the composer already: echoes of its saves of the
  // text mustn't bring it back.
  const release = holdOwnSend(id);
  let accepted: boolean;
  try {
    accepted = await queueMessageTo(
      id,
      selectedModel.value,
      message,
      skills,
      keepFoundSecrets,
      consumed.saved ? await consumed.saved : consumed.stamp,
    );
  } finally {
    release();
  }
  if (!accepted) {
    // Stopped: whether the server took the text, and cleared it, is unknown.
    if (id === draftConvId) draftAutosave.observe(null);
    return;
  }
  draftConsumed(id, consumed);
  if (id === draftConvId) followNewerRow(id);
}

async function queueMessageTo(
  conversationId: string,
  model: string,
  message: string,
  skills: string[] = [],
  keepFoundSecrets = false,
  draftUpdatedAt?: string,
): Promise<boolean> {
  if (!message.trim()) return false;
  rejectSkillsOnCommand(message, skills);
  // Same guard as sendMessage: a queued turn runs the LLM later, so an
  // unavailable model just defers the confusing "Unsupported model" error.
  // Throws (not returns) so MessageInput's catch restores the composer text.
  if (!canSendWithModel(model, readyModelIds.value, providerIds.value)) {
    const err = new Error(noModelErrorMessage());
    modelBlocked.value = true;
    throw err;
  }
  const pending = {
    conversationId,
    text: message,
    controller: new AbortController(),
  };
  pendingQueuedMessages.push(pending);
  try {
    await api.sendMessage(
      conversationId,
      {
        message: message.trim(),
        model,
        queue: true,
        skills,
        keep_found_secrets: keepFoundSecrets || undefined,
        draft_updated_at: draftUpdatedAt,
      },
      pending.controller.signal,
    );
    props.onMessageSent?.(conversationId);
    return true;
  } catch (err) {
    if (pending.controller.signal.aborted) return false;
    console.error("Failed to queue message:", err);
    throw err;
  } finally {
    const index = pendingQueuedMessages.indexOf(pending);
    if (index !== -1) pendingQueuedMessages.splice(index, 1);
  }
}

function getLiveConversation(id: string): Conversation | undefined {
  return (
    props.conversations.find((row) => row.conversation_id === id) ??
    (props.currentConversation?.conversation_id === id ? props.currentConversation : undefined)
  );
}

// A call is pinned to the conversation on screen when it is tapped. On /new,
// the draft is created only once the call can proceed, as a recording's is,
// and belongs to this composer session even if the user navigates meanwhile.
function captureLiveConversation(): LiveCallDestination {
  if (!canSendWithModel(selectedModel.value, readyModelIds.value, providerIds.value)) {
    throw new Error(noModelErrorMessage());
  }
  const conversationId = props.conversationId;
  const isDraft = !conversationId || !!props.currentConversation?.is_draft;
  const creation = { model: selectedModel.value, cwd: selectedCwd.value || undefined };
  const sessionVersion = draftSessionVersion;
  const draft = { text: draftText, newSessionVersion: newDraftSessionVersion };
  return {
    conversationId,
    conversation: props.currentConversation,
    settings: isDraft
      ? { ...creation, conversation_options: buildConversationOptions() }
      : undefined,
    prepareConversation: () =>
      sessionVersion === draftSessionVersion
        ? ensureDraftConversation(draftText, creation)
        : createDraftForSession(draft, sessionVersion, creation),
  };
}

const sendingQueuedNow = ref<string | null>(null);

async function sendQueuedMessageNow(queuedId: string) {
  if (!props.conversationId || sendingQueuedNow.value) return;
  sendingQueuedNow.value = queuedId;
  try {
    await api.sendQueuedMessageNow(props.conversationId, queuedId);
  } catch (err) {
    console.error("Failed to send queued message now:", err);
    error.value = err instanceof Error ? err.message : "Failed to send queued message now";
  } finally {
    sendingQueuedNow.value = null;
  }
}

async function cancelQueuedMessages() {
  if (!props.conversationId) return;
  try {
    await api.cancelQueuedMessages(props.conversationId);
  } catch (err) {
    console.error("Failed to cancel queued messages:", err);
  }
}

async function cancelQueuedMessage(queuedId: string) {
  if (!props.conversationId) return;
  const queued = queuedGhosts.value.find(({ id }) => id === queuedId);
  const text = queued ? queuedMessageRestoreText(queued) : "";
  try {
    await api.cancelQueuedMessage(props.conversationId, queuedId);
    if (!composerText && text) seedComposer(text);
  } catch (err) {
    console.error("Failed to cancel queued message:", err);
  }
}

async function retryQueuedMessage(queuedId: string) {
  if (!props.conversationId) return;
  try {
    await api.retryQueuedMessage(props.conversationId, queuedId);
  } catch (err) {
    console.error("Failed to retry queued message:", err);
    error.value = err instanceof Error ? err.message : "Failed to retry queued message";
  }
}

// Ghost pending messages derived from the open conversation's queued_messages
// JSON array (not messages rows). Rendered at the bottom of the conversation.
const queuedGhosts = computed(() => {
  perfCount("chat.queuedGhosts");
  return parseQueuedMessages(props.currentConversation?.queued_messages);
});
const visibleQueuedGhosts = useVisibleQueuedMessages(() =>
  conversationViewMode.value === "brief"
    ? queuedGhosts.value.filter((qm) => !hiddenInBrief(qm))
    : queuedGhosts.value,
);
const queueMenu = computed(() =>
  queueMenuActions(queuedGhosts.value, visibleQueuedGhosts.value, conversationViewMode.value === "brief"),
);

// Build the conversation_options bundle from the composer's settings: its
// profile (for the system prompt), and what the composer shows for the rest,
// which override the profile's. Notifications, which it doesn't show, come
// from the profile. Used when promoting an autosaved draft on
// first send — the draft is created (via POST /draft autosave) without
// options, so the selection only reaches the server on the promoting chat
// request.
function buildConversationOptions(): ChatRequest["conversation_options"] {
  const {
    thinking_level,
    tool_overrides,
    compact_nudge_tokens,
    idle_compaction_minutes,
    idle_compaction_prompt,
    cache_keep_warm_minutes,
  } = composerSettings.value;
  return {
    profile: composerProfile.value?.name,
    thinking_level,
    tool_overrides: { ...tool_overrides },
    compact_nudge_tokens,
    idle_compaction_minutes,
    idle_compaction_prompt,
    cache_keep_warm_minutes,
  };
}

// A narrated review recorded outside a live conversation goes, like a
// composer recording, to this page's draft; if the page has moved on by the
// time it's sent (or is archived), elsewhere (see ReviewConversationStart).
function startReviewConversation(): ReviewConversationStart {
  if (!canSendWithModel(selectedModel.value, readyModelIds.value, providerIds.value)) {
    throw new Error(noModelErrorMessage());
  }
  const sessionVersion = draftSessionVersion;
  const archived = !!props.currentConversation?.archived;
  const onPage = () => !archived && sessionVersion === draftSessionVersion;
  const settings = () => ({
    model: selectedModel.value,
    conversation_options: buildConversationOptions(),
  });
  return {
    settings: {
      ...settings(),
      cwd: props.currentConversation?.cwd || selectedCwd.value || undefined,
    },
    draft: () => (onPage() ? (draftConvId ?? undefined) : undefined),
    async resolve(cwd) {
      if (!onPage()) return undefined;
      // Read before waiting: the page may change while the draft is made.
      const now = settings();
      const conversationId = await ensureDraftConversation(inflightDraft?.text ?? draftText, {
        model: now.model,
        cwd,
      });
      return { conversationId, settings: { ...now, cwd } };
    },
  };
}

// Shows the conversation a sent review started, unless the user is in a
// conversation of their own or has moved on since the send began.
function followReviewConversation() {
  const sessionVersion = draftSessionVersion;
  const wanted = (id: string) => {
    const viewed = props.currentConversation;
    const inConversation = !!viewed && !viewed.is_draft && !viewed.archived;
    return !inConversation && sessionVersion === draftSessionVersion && props.conversationId !== id;
  };
  return (id: string) => {
    if (!wanted(id)) return;
    api
      .getConversationBySlug(id)
      .then((started) => {
        if (started && wanted(id)) {
          if (showDiffViewer.value) retargetReviewConversation(id);
          props.onSelectConversation?.(started);
        }
      })
      .catch((err) => console.error("Failed to open the review's conversation:", err));
  };
}

// The new conversation's view replaces the composer before MessageInput's
// own clear, which then skips the changed session, so the sent text leaves
// the new-conversation slot here, unless a newer composition took it over.
async function sendFirstMessage(prompt: string, skills: string[] = [], keepFoundSecrets = false) {
  const session = newDraftSessionVersion;
  await startFirstMessage(prompt, skills, keepFoundSecrets);
  if (session === newDraftSessionVersion) clearCachedDraft(null);
}

async function startFirstMessage(prompt: string, skills: string[], keepFoundSecrets: boolean) {
  if (!props.onFirstMessage) return;
  if (!canSendWithModel(selectedModel.value, readyModelIds.value, providerIds.value)) {
    throw new Error(noModelErrorMessage());
  }
  if (selectedCwd.value) {
    const validation = await api.validateCwd(selectedCwd.value);
    if (!validation.valid) {
      throw new Error(`Invalid working directory: ${validation.error}`);
    }
  }
  await props.onFirstMessage(
    prompt,
    selectedModel.value,
    selectedCwd.value || undefined,
    buildConversationOptions(),
    skills,
    keepFoundSecrets,
  );
}

async function forkConversation(messageId?: string) {
  if (!props.conversationId) return;
  try {
    const forked = await api.forkConversation(props.conversationId, { messageId });
    props.onSelectConversation?.(forked);
  } catch (err) {
    console.error("Failed to fork conversation:", err);
    error.value = err instanceof Error ? err.message : "Failed to fork conversation";
  }
}
const forkHandler = (messageId: string) => {
  void forkConversation(messageId);
};

async function submitTranscriptionCommand(path: string, transcriptionContext: string) {
  const preparation = prepareRecording(inflightDraft?.text ?? draftText);
  try {
    sending.value = true;
    error.value = null;
    const destination = await preparation.resolve();
    await destination.complete(path, transcriptionContext);
  } finally {
    preparation.release();
    sending.value = false;
  }
}

function prepareRecording(text: string): RecordingPreparation {
  const origin = props.conversationId;
  const sent = composerText;
  const sessionVersion = draftSessionVersion;
  const draft = { text, newSessionVersion: newDraftSessionVersion };
  const isDraft = !props.conversationId || !!props.currentConversation?.is_draft;
  const options = {
    model: selectedModel.value,
    cwd: isDraft ? selectedCwd.value || undefined : undefined,
    conversation_options: isDraft ? buildConversationOptions() : undefined,
  };
  const creation = { model: options.model, cwd: options.cwd };
  let savedId = origin;
  let accepted = false;
  // The recorder owns retries until it closes; autosave must not create a
  // competing destination after a failed attempt.
  if (!origin) draftAutosave.cancel();
  // The saved text the recording takes, in case the composer moves on: the
  // version its save, started now rather than after the debounce, gets.
  let taken = NO_DRAFT;
  if (origin && origin === draftConvId && text === draftText) {
    const waiting = draftAutosave.reset();
    if (waiting !== null) saveLeftBehind(origin, waiting);
    taken = consumeDraft(origin);
  }

  return {
    async resolve() {
      error.value = null;
      try {
        if (!savedId) {
          savedId = await (sessionVersion === draftSessionVersion
            ? ensureDraftConversation(text, creation)
            : createDraftForSession(draft, sessionVersion, creation));
        }
        const conversationId = savedId;
        return {
          conversationId,
          async returnTo(stillWanted) {
            try {
              const conversation = await api.getConversationBySlug(conversationId);
              if (!conversation) throw new Error("The recording's conversation no longer exists.");
              if (stillWanted()) props.onSelectConversation?.(conversation);
            } catch (err) {
              if (stillWanted()) error.value = err instanceof Error ? err.message : String(err);
            }
          },
          async complete(path, context) {
            error.value = null;
            const suffix = context.trim();
            try {
              await postSubmittedDraft(
                conversationId,
                text,
                (draftUpdatedAt) =>
                  api.sendMessage(conversationId, {
                    message: `${SLASH_COMMANDS.TRANSCRIPTION.command} ${path}${suffix ? `\n${suffix}` : ""}`,
                    ...options,
                    draft_updated_at: draftUpdatedAt,
                  }),
                conversationId === origin ? taken : undefined,
              );
              accepted = true;
              forgetUnsaved(origin ?? null, sent);
              forgetUnsaved(conversationId, sent);
            } catch (err) {
              const detail = err instanceof Error ? err.message : String(err);
              error.value = `Failed to submit recording to ${conversationId}: ${detail}. Retry in that conversation with /transcription ${path}`;
              throw err;
            }
          },
        };
      } catch (err) {
        error.value = err instanceof Error ? err.message : String(err);
        throw err;
      }
    },
    release() {
      if (!origin && !accepted && sessionVersion === draftSessionVersion) {
        draftAutosave.schedule(draftText);
      }
    },
  };
}

function handleRecordingUnsent(path: string, cause: unknown) {
  const detail = cause instanceof Error ? cause.message : String(cause);
  error.value = `${detail}. Retry with /transcription ${path}`;
}

// Conversation ids with sends from THIS tab in flight, and how many. Their
// pending mirror entries are ours: the reconcile watch must keep treating them
// as the composer's own text (see CachedDraft.pending), so an echo cannot clear
// a composer whose send may yet fail, nor bring back text it sent.
const ownSends = new Map<string, number>();
function holdOwnSend(id: string): () => void {
  ownSends.set(id, (ownSends.get(id) ?? 0) + 1);
  let held = true;
  return () => {
    if (!held) return;
    held = false;
    const left = (ownSends.get(id) ?? 1) - 1;
    if (left > 0) ownSends.set(id, left);
    else ownSends.delete(id);
  };
}

// The saved text a send from a composer consumes, for the server to clear
// it with the send: stamp is the draft_updated_at the composer was synced to
// as the send took its text ("" for none; undefined, none known), or saved
// resolves to the version a save of the composer's text then in flight got.
// Text saved after that, say on another device, isn't the send's. changes is
// composerChanges then (-1: not the focused composer's); shown, whether the
// composer still showed text (Queue empties it first).
interface ConsumedDraft {
  stamp: string | undefined;
  saved?: Promise<string | undefined>;
  changes: number;
  shown?: boolean;
}
const NO_DRAFT: ConsumedDraft = { stamp: "", changes: -1 };

// Takes conversationId's focused composer text for a send, now. Callers await
// saved only if set: yielding lets a render run first.
function consumeDraft(conversationId: string): ConsumedDraft {
  if (conversationId !== draftConvId) return NO_DRAFT;
  return {
    ...consumed(conversationId, draftSyncedAt || undefined, composerChanges),
    shown: composerText !== "",
  };
}

// Takes text sent for a composer no longer shown (a send that waited for its
// draft's creation, say) by the version of the localStorage mirror holding
// it, if one does.
function consumeOffscreen(conversationId: string, text: string): ConsumedDraft {
  const cached = loadCachedDraft(conversationId);
  if (!cached) return { stamp: undefined, changes: -1 };
  if (cached.value !== text) return NO_DRAFT;
  return consumed(conversationId, cached.basedOn || undefined, -1);
}

function consumed(conversationId: string, stamp: string | undefined, changes: number) {
  const put = draftPuts.get(conversationId);
  return {
    stamp,
    saved: put?.then(
      (acked) => (compareStamps(acked, stamp ?? "") > 0 ? acked : stamp),
      () => stamp,
    ),
    changes,
  };
}

// A send that consumed the composer's text was accepted: the server cleared
// that text, so saving "" is a no-op. A composer that changed since holds
// text the server may not have. Text typed into a composer Queue emptied
// saves now, though it saved the same before: it is what the server should
// have after the send's clear, and the mirror's version is older than that
// clear. Not text the composer still showed, which MessageInput clears next,
// nor a seed (say, entering the conversation again), which the server has.
function draftConsumed(conversationId: string, consumed: ConsumedDraft) {
  if (consumed.stamp === "" || conversationId !== draftConvId) return;
  if (composerChanges === consumed.changes) {
    draftAutosave.observe("");
    return;
  }
  draftAutosave.observe(null);
  if (consumed.shown || composerText === lastSeededValue) return;
  draftAutosave.schedule(draftText);
  draftAutosave.flush();
}

// The conversation whose composer's send was just accepted while the
// composer still showed the sent text, which MessageInput clears next and
// reports with draft-cleared: that clear saves nothing, the send having
// cleared the server's copy.
let sentFrom: string | null = null;

// A send from id's composer was accepted. A composer MessageInput cleared
// already (Queue, Send Now) follows text saved elsewhere meanwhile now; one
// it clears yet, then, unless it changed since the send took its text: its
// clear saves "" then.
function composerSent(id: string, consumed: ConsumedDraft) {
  if (id !== draftConvId) return;
  if (composerText === "") followNewerRow(id);
  else if (composerChanges === consumed.changes) sentFrom = id;
}

// postSubmittedDraft runs the chat POST for a composer's text with its mirror
// entry flagged pending, then clears the accepted text, or unflags it if the
// POST fails. post gets the stamp of the saved text the send consumes: the
// focused composer's if it still shows text, else what taken consumed when
// the text was taken (a recording's, as it started), else the mirror's.
async function postSubmittedDraft<T>(
  conversationId: string,
  text: string,
  post: (draftUpdatedAt: string | undefined) => Promise<T>,
  taken?: ConsumedDraft,
): Promise<T> {
  const consumed =
    conversationId === draftConvId && text === draftText
      ? consumeDraft(conversationId)
      : (taken ?? consumeOffscreen(conversationId, text));
  const restore = markCachedDraftPending(conversationId, text);
  const release = holdOwnSend(conversationId);
  let result: T;
  try {
    result = await post(consumed.saved ? await consumed.saved : consumed.stamp);
  } catch (err) {
    restore();
    throw err;
  } finally {
    release();
  }
  if (consumed !== taken) {
    draftConsumed(conversationId, consumed);
    composerSent(conversationId, consumed);
  }
  clearSubmittedDraft(conversationId, text);
  props.onMessageSent?.(conversationId);
  return result;
}

function clearSubmittedDraft(conversationId: string, text: string) {
  // Acceptance belongs to the submitted composer even if it is now offscreen.
  // Leave subsequent edits, and the newly selected conversation, untouched.
  if (loadCachedDraft(conversationId)?.value === text) clearCachedDraft(conversationId);
  if (props.conversationId === conversationId && draftText === text && composerText === text) {
    draftAutosave.cancel();
    seedComposer("");
    lastSeededValue = "";
  }
}

// Sends a command typed in conversationId's composer (/btw, /model), which
// records no message the composer's text would wait on, so it consumes the
// saved text like queueMessage does.
async function sendComposerCommand(conversationId: string, request: ChatRequest) {
  if (conversationId === draftConvId) draftAutosave.cancel();
  const consumed = consumeDraft(conversationId);
  const release = holdOwnSend(conversationId);
  let accepted: Awaited<ReturnType<typeof api.sendMessage>>;
  try {
    accepted = await api.sendMessage(conversationId, {
      ...request,
      draft_updated_at: consumed.saved ? await consumed.saved : consumed.stamp,
    });
  } finally {
    release();
  }
  draftConsumed(conversationId, consumed);
  composerSent(conversationId, consumed);
  return accepted;
}

// fromComposer false: a message the UI sends for a button, which leaves the
// composer's text alone.
async function sendMessage(
  message: string,
  skills: string[] = [],
  keepFoundSecrets = false,
  fromComposer = true,
) {
  if (!message.trim() || sending.value) return;
  const trimmedMessage = message.trim();
  const transcriptionCommand =
    trimmedMessage === SLASH_COMMANDS.TRANSCRIPTION.command ||
    trimmedMessage.startsWith(`${SLASH_COMMANDS.TRANSCRIPTION.command} `);
  const dispatch = composerDispatch(message, {
    isChildConversation: !!props.currentConversation?.parent_conversation_id,
  });
  rejectSkillsOnCommand(trimmedMessage, skills);
  if (dispatch.route === "queue" && !transcriptionCommand) {
    await queueMessage(trimmedMessage, skills, keepFoundSecrets);
    return;
  }
  if (dispatch.route === "btw-blocked") {
    const err = new Error("/btw is unavailable in child conversations.");
    error.value = err.message;
    throw err;
  }

  // Guard every send path on actually having a model. Shelley used to fall
  // back to a hardcoded "claude-sonnet-4.6" here, which the server then
  // rejected with a confusing "Unsupported model" naming an id the user never
  // picked. Fail locally with setup advice instead. Slash commands that don't
  // hit the LLM (/fork, /diff, /archive, ...) are handled below and stay
  // usable; the checks live on the paths that need a model.
  //
  // THROW rather than return: MessageInput clears the textarea optimistically
  // and only restores it in its catch ("Keep the message on error so user can
  // retry"). Returning would look like success and silently discard what the
  // user typed — along with its cached draft — exactly when they can't send.
  if (
    !canSendWithModel(selectedModel.value, readyModelIds.value, providerIds.value) &&
    needsModel(trimmedMessage)
  ) {
    const err = new Error(noModelErrorMessage());
    modelBlocked.value = true;
    throw err;
  }

  if (transcriptionCommand) {
    const [commandLine, ...contextLines] = trimmedMessage.split("\n");
    const path = commandLine.slice(SLASH_COMMANDS.TRANSCRIPTION.command.length).trim();
    if (!path) throw new Error("Provide a recording path to transcribe.");
    await submitTranscriptionCommand(path, contextLines.join("\n").trim());
    return;
  }

  if (dispatch.route === "btw") {
    if (!props.conversationId || props.currentConversation?.is_draft) {
      const err = new Error("Start a conversation before asking BTW.");
      error.value = err.message;
      throw err;
    }
    if (!dispatch.question) {
      if (!scrollToLatestBtw()) {
        const err = new Error("Ask a BTW question first.");
        error.value = err.message;
        throw err;
      }
      return;
    }
    try {
      error.value = null;
      const originID = props.conversationId;
      const accepted = await sendComposerCommand(originID, {
        message,
        model: selectedModel.value,
        keep_found_secrets: keepFoundSecrets || undefined,
      });
      if (accepted.btw) {
        btwStore.upsert(accepted.btw);
        await btwStore.refreshChild(accepted.btw.conversation_id);
      }
    } catch (err) {
      error.value = err instanceof Error ? err.message : "Failed to start BTW";
      throw err;
    }
    return;
  }

  if (trimmedMessage === SLASH_COMMANDS.FORK.command) {
    await forkConversation();
    return;
  }
  // /clear starts a fresh generation in the same conversation: it drops the
  // prior context and re-hydrates a vanilla system prompt (like compaction,
  // but without the summary). No-op when there is no conversation yet.
  if (trimmedMessage === SLASH_COMMANDS.CLEAR.command) {
    if (!props.conversationId) return;
    try {
      error.value = null;
      await handleStartNewGeneration();
    } catch (err) {
      console.error("Failed to run /clear:", err);
      error.value = err instanceof Error ? err.message : "Failed to clear conversation";
    }
    return;
  }
  // /model and /compact-debug are handled server-side synchronously (they
  // return immediately without starting a turn), so they must NOT flip the
  // agent-working state — otherwise "Agent working..." would stick on. Send
  // them like a normal message but skip the working indicator.
  const syncCommand = ["/model", "/compact-debug"].find(
    (c) => trimmedMessage === c || trimmedMessage.startsWith(`${c} `),
  );
  if (syncCommand && props.conversationId) {
    try {
      sending.value = true;
      error.value = null;
      await sendComposerCommand(props.conversationId, {
        message: trimmedMessage,
        model: selectedModel.value,
      });
    } catch (err) {
      console.error(`Failed to run ${syncCommand}:`, err);
      error.value = err instanceof Error ? err.message : "Unknown error";
      // MessageInput keeps the command, which the server didn't take.
      throw err;
    } finally {
      sending.value = false;
    }
    return;
  }
  if (trimmedMessage === SLASH_COMMANDS.DIFF.command) {
    openWorkspaceReview("diff");
    return;
  }
  if (trimmedMessage === SLASH_COMMANDS.ARCHIVE.command) {
    await archiveFromMenu();
    return;
  }
  if (
    trimmedMessage === SLASH_COMMANDS.TAG.command ||
    trimmedMessage.startsWith(`${SLASH_COMMANDS.TAG.command} `)
  ) {
    try {
      error.value = null;
      const current = props.currentConversation;
      if (!props.conversationId || !current || current.is_draft) {
        throw new Error("Start a conversation before tagging it.");
      }
      const args = trimmedMessage.slice(SLASH_COMMANDS.TAG.command.length).trim();
      const tags = parseTags(current);
      if (!args) {
        tagDraft.value = { id: props.conversationId, tags };
      } else {
        const edits = parseTagCommand(args);
        sending.value = true;
        props.onConversationUpdate?.(await api.editConversationTags(props.conversationId, edits));
      }
    } catch (err) {
      error.value = err instanceof Error ? err.message : "Failed to update tags";
      throw err;
    } finally {
      sending.value = false;
    }
    return;
  }
  if (
    trimmedMessage === SLASH_COMMANDS.RENAME.command ||
    trimmedMessage.startsWith(`${SLASH_COMMANDS.RENAME.command} `)
  ) {
    const requestedSlug = trimmedMessage.slice(SLASH_COMMANDS.RENAME.command.length).trim();
    if (!props.conversationId) {
      const err = new Error("Start a conversation before renaming it.");
      error.value = err.message;
      throw err;
    }
    if (!requestedSlug) {
      error.value = null;
      renameError.value = "";
      const name = props.currentConversation?.slug ?? "";
      renameDraft.value = {
        conversationId: props.conversationId,
        originalName: name,
        name,
        generating: false,
      };
      return;
    }
    try {
      sending.value = true;
      error.value = null;
      const conversation = await api.renameConversation(props.conversationId, requestedSlug);
      props.onConversationUpdate?.(conversation);
    } catch (err) {
      console.error("Failed to run /rename:", err);
      error.value = err instanceof Error ? err.message : "Failed to rename conversation";
      throw err;
    } finally {
      sending.value = false;
    }
    return;
  }
  // /compact [instructions] asks the agent to compact its context in place.
  if (
    trimmedMessage === SLASH_COMMANDS.COMPACT.command ||
    trimmedMessage.startsWith(`${SLASH_COMMANDS.COMPACT.command} `)
  ) {
    const instructions = trimmedMessage.slice(SLASH_COMMANDS.COMPACT.command.length).trim();
    await handleCompactInPlace(instructions || undefined, keepFoundSecrets);
    return;
  }
  if (
    trimmedMessage === SLASH_COMMANDS.NEW.command ||
    trimmedMessage.startsWith(`${SLASH_COMMANDS.NEW.command} `)
  ) {
    const prompt = trimmedMessage.slice(SLASH_COMMANDS.NEW.command.length).trim();
    if (!(await props.onNewConversation())) throw new Error("Failed to start new conversation");
    await nextTick();
    if (!prompt || !props.onFirstMessage) return;
    try {
      sending.value = true;
      error.value = null;
      agentWorking.value = true;
      streamingText.value = "";
      streamingThinking.value = "";
      await sendFirstMessage(prompt, [], keepFoundSecrets);
    } catch (err) {
      console.error("Failed to send /new message:", err);
      error.value = err instanceof Error ? err.message : "Unknown error";
      agentWorking.value = false;
    } finally {
      sending.value = false;
    }
    return;
  }

  if (trimmedMessage.startsWith("!")) {
    const shellCommand = trimmedMessage.slice(1).trim();
    if (shellCommand) {
      const terminal: EphemeralTerminal = {
        id: `term-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`,
        command: shellCommand,
        closeOnExit: isInteractiveShellLaunch(shellCommand),
        cwd:
          props.currentConversation?.cwd ||
          selectedCwd.value ||
          window.__SHELLEY_INIT__?.default_cwd ||
          "/",
        createdAt: new Date(),
        // Owned by the conversation it was launched from. On /new there is no
        // conversation yet, so it starts global.
        conversationId: props.conversationId ?? null,
      };
      props.setEphemeralTerminals((prev) => [...prev, terminal]);
      if (terminal.closeOnExit) {
        terminalAutoFocusId.value = terminal.id;
      }
      setTimeout(() => scrollToBottom(), 100);
    }
    return;
  }

  let undoSubmit: (() => void) | undefined;
  try {
    sending.value = true;
    error.value = null;
    agentWorking.value = true;
    streamingText.value = "";
    streamingThinking.value = "";

    // The send consumes the saved text and clears it; a save waiting (Send
    // Now's "") could erase text another device saved since.
    if (fromComposer && props.conversationId && props.conversationId === draftConvId) {
      draftAutosave.cancel();
    }
    // A pending autosave now finishes without pulling navigation back to its
    // origin. Bind normal sends just like recordings before waiting for it.
    const submittedDraft = inflightDraft?.text ?? draftText;
    const session = props.conversationId ?? null;
    const sent = composerText;
    const isDraft = !props.conversationId || !!props.currentConversation?.is_draft;
    const request: ChatRequest = {
      message: message.trim(),
      model: selectedModel.value,
      cwd: isDraft ? selectedCwd.value || undefined : undefined,
      conversation_options: isDraft ? buildConversationOptions() : undefined,
      skills,
      keep_found_secrets: keepFoundSecrets || undefined,
    };
    if (isDraft && fromComposer)
      undoSubmit = props.onComposerSubmit?.(request.message, selectedCwd.value || null);
    let effectiveId = props.conversationId || draftConvId;
    if (!effectiveId && inflightCreate) effectiveId = await inflightCreate;
    if (!effectiveId && props.onFirstMessage) {
      const start = fromComposer ? sendFirstMessage : startFirstMessage;
      await start(message.trim(), skills, keepFoundSecrets);
    } else if (effectiveId) {
      const id = effectiveId;
      const inputSequence = fromComposer
        ? (pendingRequest(id)?.wait_details.input_sequence_id ??
          activity.waitDetails(id)?.input_sequence_id)
        : undefined;
      const accepted = fromComposer
        ? await postSubmittedDraft(id, submittedDraft, (draftUpdatedAt) =>
            api.sendMessage(id, { ...request, draft_updated_at: draftUpdatedAt }),
          )
        : await api.sendMessage(id, { ...request, draft_updated_at: "" }).then((accepted) => {
            props.onMessageSent?.(id);
            return accepted;
          });
      if (accepted.status === "accepted" && inputSequence) forgetInputDismissal(id, inputSequence);
      // A queued message starts no turn (e.g. it waits behind a failed
      // recording), so drop the optimistic indicator for the server's state.
      if (accepted.status === "queued" && id === currentConversationId) {
        agentWorking.value = messageStore.getTransient(id).agentWorking;
      }
    }
    if (fromComposer) forgetUnsaved(session, sent);
  } catch (err) {
    console.error("Failed to send message:", err);
    error.value = err instanceof Error ? err.message : "Unknown error";
    agentWorking.value = false;
    undoSubmit?.();
    throw err;
  } finally {
    sending.value = false;
  }
}

async function handleResumeInterrupted() {
  const conversationId = props.conversationId;
  if (!conversationId || resumingInterrupted.value || !conversationInterrupted.value) return;
  try {
    resumingInterrupted.value = true;
    error.value = null;
    const status = await api.resumeConversation(conversationId);
    if (status !== "resuming") resumingInterrupted.value = false;
  } catch (err) {
    console.error("Failed to resume interrupted conversation:", err);
    resumingInterrupted.value = false;
    if (props.conversationId === conversationId) {
      error.value = err instanceof Error ? err.message : "Failed to resume conversation";
    }
  }
}

async function handleCancel() {
  if (!props.conversationId || cancelling.value) return;
  const queued = queuedGhosts.value;
  const pending = pendingQueuedMessages.filter(
    ({ conversationId }) => conversationId === props.conversationId,
  );
  const pendingText = pending.map(({ text }) => text).join("\n");
  const queuedText = [...queued.map(queuedMessageRestoreText), ...pending.map(({ text }) => text)]
    .filter(Boolean)
    .join("\n");
  pending.forEach(({ controller }) => controller.abort());
  try {
    cancelling.value = true;
    await api.cancelConversation(props.conversationId);
    if (!composerText && queuedText) seedComposer(queuedText);
    agentWorking.value = false;
  } catch (err) {
    console.error("Failed to cancel conversation:", err);
    error.value = "Failed to cancel. Please try again.";
    if (!composerText && pendingText) seedComposer(pendingText);
  } finally {
    cancelling.value = false;
  }
}

/** Asks the agent to compact its context in place, with optional extra
 * instructions (from /compact <instructions>) appended after a blank line.
 * A conversation started without the compact_in_place tool gets it first;
 * the server refuses that mid-turn (compactInPlaceBusy keeps the button
 * disabled then). */
async function handleCompactInPlace(
  instructions?: string,
  keepFoundSecrets = false,
  fromComposer = true,
) {
  const conversationId = props.conversationId;
  if (!conversationId) return;
  if (!compactInPlaceEnabled.value) {
    error.value = null;
    let enabled: Conversation;
    // A typed /compact is the composer's send already: the composer keeps
    // the text it sends meanwhile.
    const release = fromComposer ? holdOwnSend(conversationId) : () => {};
    try {
      enabled = await api.enableCompactInPlace(conversationId);
    } catch (err) {
      // The user may have moved on while that was in flight.
      if (props.conversationId === conversationId) {
        error.value = err instanceof Error ? err.message : String(err);
      }
      return;
    } finally {
      release();
    }
    props.onConversationUpdate?.(enabled);
    if (props.conversationId !== conversationId) return;
  }
  await sendMessage(
    instructions ? `${COMPACT_IN_PLACE_REQUEST}\n\n${instructions}` : COMPACT_IN_PLACE_REQUEST,
    [],
    keepFoundSecrets,
    fromComposer,
  );
}

async function handleStartNewGeneration() {
  if (!props.conversationId) return;
  const conversation = await api.startNewGeneration(props.conversationId);
  props.onConversationUpdate?.(conversation);
}

async function handleUnarchive() {
  if (!props.conversationId) return;
  try {
    const conversation = await api.unarchiveConversation(props.conversationId);
    props.onConversationUnarchived?.(conversation);
  } catch (err) {
    console.error("Failed to unarchive conversation:", err);
  }
}

function handleOpenDiffViewer(
  commit: string,
  cwd?: string,
  machine?: string,
  file?: string,
  root: string | null = cwd ?? null,
) {
  beginReview(machine, root ?? undefined);
  reviewCheckout.value = cwd;
  reviewSelection.value = {
    diff: commit,
    to: commit === "working" ? "working" : "self",
    file: file ?? null,
  };
  showDiffViewer.value = true;
}

function handleMessageComment(messageId: string, snippet: string) {
  diffCommentText.value = buildMessageQuote(messageId, snippet);
}

function handleInsertFromTerminal(text: string) {
  composerInjectedText.value = text;
}

// Overflow-menu action handlers. Closing the menu is owned by ChatOverflowMenu
// (the PrimeVue Popover hides itself on click); these just perform the action.
function openExternalLink(url: string) {
  window.open(url, "_blank");
}
// Open an in-app interactive shell terminal, mirroring the command palette's
// "Open Terminal" action (and the openTerminalTrigger watch below). Used by the
// overflow menu's Terminal item and its keyboard shortcut.
function openInAppTerminal() {
  const cwd =
    props.currentConversation?.cwd ||
    selectedCwd.value ||
    window.__SHELLEY_INIT__?.default_cwd ||
    "/";
  const terminal: EphemeralTerminal = {
    id: `term-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`,
    command: INTERACTIVE_SHELL_COMMAND,
    closeOnExit: true,
    cwd,
    createdAt: new Date(),
    conversationId: props.conversationId ?? null,
  };
  props.setEphemeralTerminals((prev) => [...prev, terminal]);
  terminalAutoFocusId.value = terminal.id;
  setTimeout(() => scrollToBottom(), 100);
}
// Focus an already-open terminal if there is one, otherwise open a new one.
// Used by the Ctrl+` shortcut: a repeat press should bring you back to the
// existing shell rather than spawning another. Setting terminalAutoFocusId lets
// TerminalPanel un-minimize, activate that tab, and focus its view.
function focusOrOpenTerminal() {
  const id = terminalPanelRef.value?.getSelectedTerminalId();
  if (id) {
    // Reset to null first so re-focusing the terminal that's already in
    // autoFocusId still fires TerminalPanel's watcher (it watches the value,
    // not a trigger). nextTick re-assigns the id to run the focus effect.
    terminalAutoFocusId.value = null;
    nextTick(() => {
      terminalAutoFocusId.value = id;
    });
    return;
  }
  openInAppTerminal();
}
function openExport() {
  window.open(`/export/${props.conversationId}`, "_blank", "noopener");
}
async function archiveFromMenu() {
  if (!canArchive.value || !props.conversationId || !props.onArchiveConversation) return;
  try {
    await props.onArchiveConversation(props.conversationId);
  } catch (err) {
    console.error("Failed to archive conversation:", err);
  }
}

// Reserve only the terminal chord before either renderer encodes it for the shell.
function handleTerminalShortcut(e: KeyboardEvent) {
  if (!isInsideTerminal(e)) return;
  if (e.defaultPrevented || isImeComposing(e) || matchChatInterfaceAction(e) !== "terminal") return;
  e.preventDefault();
  e.stopPropagation();
  if (e.repeat || hasOpenDialog()) return;
  terminalPanelRef.value?.minimize();
  focusMessageInput();
}

// Keyboard shortcuts for the overflow-menu actions this component owns. Each
// case invokes the same handler as the corresponding menu click (Terminal is
// the one deliberate exception: the shortcut re-focuses an existing terminal
// rather than always opening a new one), and is gated by the same availability
// the menu uses (see the ChatOverflowMenu props bound in the template) so a
// shortcut never fires for a hidden item. The palette (Cmd/Ctrl+K) and file
// finder (Cmd/Ctrl+P) are handled in App.vue, which owns those modals.
// See utils/menuShortcuts.ts for the combos.
function handleMenuShortcut(e: KeyboardEvent) {
  const action = matchChatInterfaceAction(e);
  if (!action) return;
  if (e.defaultPrevented || isImeComposing(e) || terminalOwnsKey(e) || hasOpenDialog()) return;
  switch (action) {
    case "diffs":
      if (!gitActions.value) return;
      openWorkspaceReview("diff");
      break;
    case "gitGraph":
      if (!canOpenChatGraph.value && !gitActions.value) return;
      openChatGraph();
      break;
    case "terminal":
      if (!e.repeat) focusOrOpenTerminal();
      break;
    case "archive":
      if (canArchive.value) void archiveFromMenu();
      break;
    case "export":
      if (!props.conversationId || messages.value.length === 0) return;
      openExport();
      break;
    case "editAgentsMd":
      showAgentsMdEditor.value = true;
      break;
    case "checkVersion":
      openVersionModal();
      break;
    case "brevity":
      if (!e.repeat) toggleConversationViewMode();
      break;
  }
  e.preventDefault();
}

function onNewConversationClick(e: MouseEvent) {
  if (handleModifiedNavClick(e, "/new")) return;
  props.onNewConversation();
}

// ---- draft autosave ----
// The composer's text as saved, which waits while it may hold a secret
// (MessageInput's savableDraft), and composerText, the text as it is, for
// deciding what the composer holds. Deliberately NOT refs: every keystroke
// flows through them, and making them reactive would re-render
// ChatInterface (and re-run every directive's `updated` hook, including
// v-tooltip's PrimeVue style reload) per keystroke — which in a huge
// conversation makes typing crawl in Safari. MessageInput owns the live text;
// ChatInterface only pushes into the composer via draftSeed (below) when
// reconciliation decides the text must change.
let draftText = "";
let composerText = "";
// Programmatic seed for the composer. Wrapped in an object so re-seeding with
// an identical string still triggers MessageInput's watch. saved is what the
// draft keeps of value.
const draftSeed = ref<{ value: string; saved: string } | null>(null);
// Counts changes to the composer's text, seeds and edits, so a send can tell
// the composer took other text meanwhile.
let composerChanges = 0;
function seedComposer(value: string, saved = value) {
  composerChanges++;
  draftText = saved;
  handleTextChange(value);
  draftSeed.value = { value, saved };
  reportComposer(saved);
}
// App shows the new conversation or draft being composed in the drawer.
function reportComposer(value: string) {
  if (props.conversationId && !props.currentConversation?.is_draft) return;
  props.onComposerInput?.(value, selectedCwd.value || null);
}
// autosave false: text the user hasn't touched makes no draft by itself (see
// handleDraftChange). Such text comes from other pages, so MessageInput saves
// it once the server has checked it for secrets. The rest (BTW summaries)
// comes from the model, which never sees a secret.
function appendToComposer(text: string, autosave = true) {
  const value = composerText ? `${composerText}\n\n${text}` : text;
  if (autosave && composerText === draftText) {
    handleDraftChange(value);
    handleTextChange(value);
    draftSeed.value = { value, saved: value };
    return;
  }
  // Unsaved edits make the text the user's.
  const untouched = composerText === draftText || composerText === untouchedAppend;
  untouchedAppend = !autosave && untouched ? value : null;
  seedComposer(value, draftText);
}
let untouchedAppend: string | null = null;
function handleComposerDraftChange(value: string) {
  const autosave = value !== untouchedAppend;
  untouchedAppend = null;
  handleDraftChange(value, autosave);
}
const lazyDraftId = ref<string | null>(null);
let draftConvId: string | null = props.conversationId;
let inflightCreate: Promise<string> | null = null;
let draftSessionVersion = 0;
let newDraftSessionVersion = 0;
let inflightDraft: { text: string; newSessionVersion: number } | null = null;
// The `draft_updated_at` of the conversation row we last synced the composer
// to. Keystrokes stamp the localStorage mirror with this so a reload can tell
// whether the cached text is ahead of what the server acknowledged, and a send
// names it as the saved text it consumes. "" before any server row exists
// (new-conversation view) or saved text. See draftCache.
let draftSyncedAt = "";

async function ensureDraftConversation(
  value = draftText,
  creation = { model: selectedModel.value, cwd: selectedCwd.value || undefined },
): Promise<string> {
  if (draftConvId) return draftConvId;
  if (inflightCreate) return inflightCreate;
  const sessionVersion = draftSessionVersion;
  const draft = { text: value, newSessionVersion: newDraftSessionVersion };
  inflightDraft = draft;
  const p = createDraftForSession(draft, sessionVersion, creation);
  inflightCreate = p;
  try {
    return await p;
  } finally {
    if (inflightCreate === p) inflightCreate = null;
    if (inflightDraft === draft) inflightDraft = null;
  }
}

function createDraftForSession(
  draft: { text: string; newSessionVersion: number },
  sessionVersion: number,
  creation: { model: string; cwd: string | undefined },
): Promise<string> {
  const settle = props.onComposerCreate?.();
  const created = api.createDraft({ draft: draft.text, ...creation }).then((conv) => {
    // The pending create owns its latest text even after leaving /new. Move
    // that cache to the saved id, without clearing a newer /new composer.
    saveCachedDraft(conv.conversation_id, draft.text, conv.draft_updated_at ?? "");
    if (draft.newSessionVersion === newDraftSessionVersion) clearCachedDraft(null);
    // A late draft response still belongs to its caller (e.g. a recording),
    // but must not navigate away from the conversation selected meanwhile.
    if (sessionVersion !== draftSessionVersion) return conv.conversation_id;
    draftConvId = conv.conversation_id;
    draftSyncedAt = conv.draft_updated_at ?? "";
    // A model picked while this createDraft was in flight had no draft id
    // to PUT onto and would otherwise be dropped (and the row echo would
    // revert the picker). Reconcile: the picker is authoritative.
    if (conv.model && conv.model !== selectedModel.value) {
      putDraftModel(conv.conversation_id, selectedModel.value);
    }
    // App receives the complete draft row before switching conversation ids,
    // so its currentConversation fallback can identify this as a draft and
    // skip message loading without pretending the empty cache is history.
    lazyDraftId.value = conv.conversation_id;
    props.onDraftCreated?.(conv);
    return conv.conversation_id;
  });
  return created.finally(() => settle?.());
}

// Each conversation's composer text PUTs, in order: the last one in flight,
// resolving to its draft_updated_at, which a send waits out so the text it
// consumes is the version it names.
const draftPuts = new Map<string, Promise<string>>();
function chainPut(id: string, value: string): Promise<string> {
  const before = draftPuts.get(id);
  const put = before
    ? before.catch(() => "").then(() => putComposerText(id, value))
    : putComposerText(id, value);
  draftPuts.set(id, put);
  const settled = () => {
    if (draftPuts.get(id) === put) draftPuts.delete(id);
  };
  put.then(settled, settled);
  return put;
}
async function saveDraft(value: string) {
  const id = draftConvId;
  if (id) {
    // Every conversation saves its composer's text, so it follows the user
    // to other browsers and devices.
    await chainPut(id, value);
    return;
  }
  if (!value.trim()) return;
  await ensureDraftConversation(value);
}

async function putComposerText(id: string, value: string): Promise<string> {
  const conv = await api.updateDraft(id, { draft: value });
  // The server stamped draft_updated_at to acknowledge this text. Re-base
  // the live cache entry onto it so keystrokes typed while this PUT was
  // outstanding (stamped with the older time) stay ahead of the server.
  // Only advance: a row echo may have re-based onto a newer stamp already.
  const stamp = conv.draft_updated_at ?? "";
  rebaseCachedDraft(id, stamp);
  if (draftConvId !== id) return stamp;
  // Its echo may have come first, while this save was still pending. So may
  // text saved elsewhere after it, which the composer follows now. (No other
  // save waits: it would be of newer text.)
  if (draftText === value) {
    syncedWithServer(id, value, stamp);
    followNewerRow(id);
  } else if (compareStamps(stamp, draftSyncedAt) > 0) {
    draftSyncedAt = stamp;
  }
  return stamp;
}

// An idle composer, with no save waiting, takes text saved elsewhere that is
// newer than the version it was synced to, which the reconcile watch left
// alone as the composer's own save was under way. Not while the composer's
// send is: it may yet fail and keep the composer's text.
function followNewerRow(id: string) {
  const row = props.currentConversation;
  const stamp = row?.draft_updated_at ?? "";
  if (
    row?.conversation_id !== id ||
    id !== draftConvId ||
    compareStamps(stamp, draftSyncedAt) <= 0 ||
    lastSeededSession !== id ||
    composerText !== draftText ||
    draftText !== lastSeededValue ||
    ownSends.has(id)
  ) {
    return;
  }
  const text = row.draft || "";
  if (text !== draftText) seedComposer(text);
  draftAutosave.observe(text);
  syncedWithServer(id, text, stamp);
}

const draftAutosave = useDraftAutosave(saveDraft);
// Saves the text a composer left behind for id, after its save in flight.
function saveLeftBehind(id: string, value: string) {
  chainPut(id, value).catch((err) => console.warn("Failed to save composer text", err));
}
function handleDraftChange(value: string, autosave = true) {
  perfCount("chat.draftChange");
  composerChanges++;
  if (value !== "") sentFrom = null;
  draftText = value;
  if (inflightDraft) inflightDraft.text = value;
  // Mirror to localStorage SYNCHRONOUSLY before the debounced server autosave:
  // if the tab reloads (or the network silently dropped) before the PUT lands,
  // the keystroke survives, stamped with the last server draft_updated_at we
  // synced to; on next load that stamp is >= the (frozen, on failure) server
  // stamp, so the cached text wins.
  saveCachedDraft(draftConvId, value, draftSyncedAt);
  // Text that makes no draft by itself still joins a draft that exists, is
  // being created, or has a save pending; else that save would carry the
  // older text, and keep it.
  if (autosave || draftConvId || inflightCreate || draftAutosave.pending()) {
    draftAutosave.schedule(value);
  }
  reportComposer(value);
}
function handleTextChange(value: string) {
  composerText = value;
  composerWithDiffComments.value = hasDraftDiffComments(value) ? value : "";
}
function handleDraftSendStarted() {
  draftAutosave.cancel();
}
// MessageInput's send. One that fails leaves the composer its text, whose
// save draft-send-started called off: save it after all.
async function sendFromComposer(message: string, skills: string[] = [], keepFoundSecrets = false) {
  try {
    await sendMessage(message, skills, keepFoundSecrets);
  } catch (err) {
    const id = draftConvId;
    if (id && id === props.conversationId && draftText !== "" && composerText === draftText) {
      draftAutosave.schedule(draftText);
    }
    throw err;
  }
}
function handleDraftCleared() {
  draftText = "";
  handleTextChange("");
  lastSeededValue = "";
  // Draft is gone (sent or deleted): drop the local mirror so a later visit
  // doesn't resurrect it. Clear both the live id and the `null` new-view slot.
  clearCachedDraft(draftConvId);
  clearCachedDraft(null);
  // And the conversation's saved text, which a command run here (/diff,
  // !cmd) leaves. A send cleared it already, and text saved elsewhere since
  // shows now. Queue and Send Now clear the composer before sending, which
  // cancels this save.
  const id = draftConvId;
  if (id && sentFrom === id) {
    sentFrom = null;
    draftAutosave.cancel();
    followNewerRow(id);
  } else if (id) {
    draftAutosave.schedule("");
    // The send's clear may have echoed already.
    const row = props.currentConversation;
    const rowStamp = row?.draft_updated_at ?? "";
    if (
      row?.conversation_id === id &&
      row.draft === "" &&
      compareStamps(rowStamp, draftSyncedAt) > 0
    ) {
      draftSyncedAt = rowStamp;
    }
  } else {
    draftAutosave.cancel();
  }
}

const messageInputInjectedText = computed(
  () => composerInjectedText.value || diffCommentText.value || undefined,
);
const messageInputInitialRows = computed(() =>
  props.conversationId && !props.currentConversation?.is_draft ? 1 : 3,
);
const canQueue = computed(() => agentWorking.value && !!props.conversationId);

const tocTargetId = useId();

// Phones say a turn was interrupted, with Continue, in the bar above the
// composer, unless an error or the connection state, which ChatStatusContent
// shows first, has the composer row's status slot.
const interruptedBar = computed(
  () => conversationInterrupted.value && !error.value && props.streamStatus === "connected",
);
// Whether the status bar has content; phones use it only for what the
// composer row's status slot can't hold.
const showStatusContent = computed(
  () =>
    !compactComposer.value ||
    interruptedBar.value ||
    !props.conversationId ||
    props.currentConversation?.is_draft ||
    props.currentConversation?.archived,
);
const statusSlotInline = computed(
  () =>
    !!props.conversationId &&
    !props.currentConversation?.is_draft &&
    !props.currentConversation?.archived &&
    compactComposer.value,
);

const statusBarClass = computed(
  () =>
    `status-bar${props.currentConversation?.archived ? " status-bar-archived" : ""}${
      interruptedBar.value ? " status-bar-interrupted" : ""
    }${!props.conversationId || props.currentConversation?.is_draft ? " status-bar-new" : ""}`,
);

function setDiffCommentText(text: string) {
  diffCommentText.value = text;
}

// Comments submitted from the App-level file editor modal flow in via prop.
watch(
  () => props.externalCommentText,
  (v) => {
    if (v?.text) diffCommentText.value = v.text;
  },
);

function onTerminalCloseHandler(id: string) {
  if (props.onTerminalClose) {
    props.onTerminalClose(id);
  } else {
    props.setEphemeralTerminals((prev) => prev.filter((tm) => tm.id !== id));
  }
}

function selectReviewCheckout(cwd: string, machine?: string, canonical = false) {
  reviewCheckout.value = cwd;
  reviewMachine.value = {
    ...reviewMachine.value,
    expectedMachine: machine ?? reviewMachine.value.expectedMachine,
    expectedCheckout: canonical ? cwd : undefined,
  };
  reviewSelection.value = null;
}

function rememberDiffSelection() {
  const selection = diffViewerRef.value?.getSelection();
  if (!selection) return;
  if (selection.checkout) pinReviewCheckout(selection.checkout);
  if (selection.diff) reviewSelection.value = selection;
}

function retargetReviewConversation(id: string) {
  if (showDiffViewer.value) rememberDiffSelection();
  reviewMachine.value = { ...reviewMachine.value, conversationId: id };
}

function pinReviewCheckout(checkout: GitCheckout) {
  reviewCheckout.value = checkout.gitRoot;
  if (
    reviewMachine.value.expectedCheckout !== checkout.gitRoot ||
    reviewMachine.value.expectedMachine !== checkout.machine
  ) {
    reviewMachine.value = checkoutTarget(reviewMachine.value, checkout);
  }
}

function beginReview(machine?: string, root?: string) {
  const conversationId = props.conversationId ?? undefined;
  const knownHost =
    !conversationId ||
    (workspace.data.value &&
      props.currentConversation &&
      !props.currentConversation.parent_conversation_id);
  reviewWorkspaceCwd.value = props.currentConversation?.cwd || selectedCwd.value;
  reviewMachine.value = {
    conversationId,
    expectedMachine:
      machine ?? workspace.vmFor(conversationId)?.vm_name ?? (knownHost ? "" : undefined),
    expectedCheckout: root,
  };
}

async function openWorkspaceReview(view: "diff" | "graph") {
  if (showDiffViewer.value) {
    if (view === "graph") onOpenGitGraphFromDiff();
    return;
  }
  if (showGitGraph.value) {
    if (view === "diff") showReviewDiff();
    return;
  }
  reviewSelection.value = null;
  reviewCheckout.value = undefined;
  beginReview();
  const target = reviewMachine.value;
  if (canOpenChatGraph.value && target.conversationId) {
    try {
      const { paths } = await api.getRecentCheckouts(reviewWorkspaceCwd.value, target);
      if (target !== reviewMachine.value || showChatGraph.value) return;
      if (canOpenChatGraph.value && paths[0]) selectReviewCheckout(paths[0], target.expectedMachine, true);
    } catch (err) {
      if (target === reviewMachine.value) error.value = String(err);
      return;
    }
  }
  returnToDiffFromGraph.value = false;
  showDiffViewer.value = view === "diff";
  showGitGraph.value = view === "graph";
}

function openChatGraph() {
  if (!canOpenChatGraph.value) return openWorkspaceReview("graph");
  showChatGraph.value = true;
}

async function jumpFromChatGraph(id: string, source?: GraphSource) {
  showChatGraph.value = false;
  if (conversationViewMode.value !== "all") revealedSource.value = source ?? { id };
  await nextTick();
  await jumpToMessage(id, source);
}

function clearReviewTarget() {
  chatDiff.value = null;
  reviewSelection.value = null;
  reviewCheckout.value = undefined;
  reviewWorkspaceCwd.value = "";
  reviewMachine.value = {};
}

watch(
  () => props.conversationId,
  (id, previousId) => {
    if (id && !previousId && id === lazyDraftId.value) {
      if (showDiffViewer.value || showGitGraph.value) {
        retargetReviewConversation(id);
      }
      return;
    }
    diffDraftDialog.value?.close();
    if (id && id === reviewMachine.value.conversationId) return;
    showDiffViewer.value = false;
    showGitGraph.value = false;
    showChatGraph.value = false;
    returnToDiffFromGraph.value = false;
    clearReviewTarget();
  },
);

watch(
  () => props.currentConversation?.cwd || selectedCwd.value,
  (cwd) => {
    if (!reviewWorkspaceCwd.value && (showDiffViewer.value || showGitGraph.value))
      reviewWorkspaceCwd.value = cwd;
  },
);

function onDiffViewerClose() {
  if (showGitGraph.value) rememberDiffSelection();
  showDiffViewer.value = false;
  if (!showGitGraph.value) {
    clearReviewTarget();
    if (showChatGraph.value) return;
    focusMessageInputIfUnfocused();
  }
}

function saveDiffDraftNote(note: NewDraftDiffComment) {
  const block = formatDraftDiffComment(note);
  const separator =
    composerText && !composerText.endsWith("\n\n")
      ? composerText.endsWith("\n")
        ? "\n"
        : "\n\n"
      : "";
  updateDiffReviewInComposer(composerText + separator + block);
}

function editDiffDraftNote(note: DraftDiffComment, text: string) {
  updateDiffReviewInComposer(editDraftDiffComment(composerText, note, text));
}

function updateDiffReviewInComposer(value: string) {
  if (value === composerText) return;
  // Like pasted text, quoted source must pass the composer's secret check
  // before the normal draft autosave writes it.
  untouchedAppend = null;
  seedComposer(value, draftText);
}

function openDiffDraftReview(event: MouseEvent) {
  const dialog = diffDraftDialog.value;
  const anchor = event.currentTarget;
  if (!dialog || dialog.open || !(anchor instanceof HTMLElement)) return;
  const rect = anchor.getBoundingClientRect();
  dialog.style.setProperty("--review-top", `${rect.bottom + 6}px`);
  dialog.style.setProperty("--review-left", `${rect.left}px`);

  dialog.showModal();
  diffDraftReviewOpen.value = true;
}

function dismissDiffDraftBackdrop(event: MouseEvent) {
  const dialog = diffDraftDialog.value;
  if (!dialog) return;
  const rect = dialog.getBoundingClientRect();
  if (
    event.clientX < rect.left ||
    event.clientX > rect.right ||
    event.clientY < rect.top ||
    event.clientY > rect.bottom
  )
    dialog.close();
}

function onDiffDraftClose() {
  diffDraftReviewOpen.value = false;
}

function goToChatDraft() {
  diffDraftDialog.value?.close();
  showChatGraph.value = false;
  showGitGraph.value = false;
  returnToDiffFromGraph.value = false;
  onDiffViewerClose();
  void nextTick(focusMessageInput);
}

function openDiffDraftFile(note: DraftDiffComment) {
  diffDraftDialog.value?.close();
  onGitGraphOpenDiff(note.diff, { gitRoot: note.root, machine: note.machine }, note.path, note.to);
}

function onOpenGitGraphFromDiff() {
  if (showGitGraph.value) {
    onDiffViewerClose();
    return;
  }
  rememberDiffSelection();
  showDiffViewer.value = false;
  showGitGraph.value = true;
  returnToDiffFromGraph.value = true;
}

function showReviewDiff() {
  if (returnToDiffFromGraph.value) onGitGraphClose();
  else showDiffViewer.value = true;
}

function onGitGraphOpenDiff(
  commit: string,
  checkout: GitCheckout,
  file?: string,
  to = commit === "working" ? "working" : "self",
) {
  pinReviewCheckout(checkout);
  returnToDiffFromGraph.value = false;
  const previous = reviewSelection.value;
  const sameRange = previous?.diff === commit && previous.to === to;
  reviewSelection.value = { diff: commit, to, file: file ?? (sameRange ? previous.file : null) };
  showDiffViewer.value = true;
}

function onGitGraphClose() {
  showGitGraph.value = false;
  if (returnToDiffFromGraph.value) {
    returnToDiffFromGraph.value = false;
    showDiffViewer.value = true;
  } else {
    clearReviewTarget();
    if (!showChatGraph.value) focusMessageInputIfUnfocused();
  }
}

// Loading bar fill class/style mirror the React conditional.
const loadingBarFillClass = computed(() => {
  const phase = loadingProgress.value?.phase;
  if (phase === "parsing" || phase === "rendering") {
    return "conversation-loading-bar-fill parsing";
  }
  const lp = loadingProgress.value;
  if (phase === "cache" || !lp?.bytesTotal || lp.bytesTotal <= 0) {
    return "conversation-loading-bar-fill indeterminate";
  }
  return "conversation-loading-bar-fill";
});
const loadingBarFillStyle = computed<Record<string, string> | undefined>(() => {
  const lp = loadingProgress.value;
  if (!lp || lp.phase !== "downloading") return undefined;
  if (lp.bytesTotal && lp.bytesTotal > 0) {
    return { width: `${Math.min(100, (lp.bytesDownloaded / lp.bytesTotal) * 100)}%` };
  }
  return undefined;
});

// Props bundle for ChatStatusContent, in the status bar and on phones the
// composer row's status slot (both, for an interrupted turn).
const statusContentProps = computed(() => {
  perfCount("chat.statusContentProps");
  return {
    currentConversation: props.currentConversation,
    conversationId: props.conversationId,
    streamStatus: props.streamStatus,
    error: error.value ?? olderPageError.value,
    agentWorking: agentWorking.value,
    activity: agentWorking.value || conversationInterrupted.value || !props.conversationId
      ? currentActivity.value
      : activity.progress(props.conversationId),
    waitingOn: currentWait.value?.waiting_on,
    inputAction: props.conversationId && currentWait.value && !conversationInterrupted.value
      ? activity.request(props.conversationId)?.wait_details?.input_action
      : undefined,
    interrupted: conversationInterrupted.value,
    resumingInterrupted: resumingInterrupted.value,
    cancelling: cancelling.value,
    selectedCwd: selectedCwd.value,
    contextWindowSize: contextWindowSize.value,
    maxContextTokens: maxContextTokens.value,
    usageIncomplete: hasOlder.value,
    usageEntries: usageEntries.value,
    otherUsageRows: otherUsageRows.value,
    messages: messages.value,
    // A conversation on a VM runs its tools there.
    hostname: workspace.vmFor(props.conversationId)?.vm_name ?? hostname,
    models: models.value,
    selectedModel: selectedModel.value,
    sending: sending.value,
    refreshingModels: refreshingModels.value,
    // A conversation's level is the server's; "" is its model's default.
    thinkingLevel: conversationLive.value ? conversationLevel() : thinkingLevel.value,
    knob: knob.value,
    cwdError: cwdError.value,
    isAssistant: props.isAssistant,
    onUnarchive: handleUnarchive,
    onClearError: () => {
      if (error.value) error.value = null;
      else olderPageError.value = null;
    },
    onCancel: handleCancel,
    onResumeInterrupted: handleResumeInterrupted,
    onCompactInPlace: () => handleCompactInPlace(undefined, false, false),
    compactInPlaceBusy: agentWorking.value && !compactInPlaceEnabled.value,
    contextNudges: contextNudgesOn.value,
    onSelectModel: setSelectedModel,
    onSelectCombination: setSelectedCombination,
    // The status readout's inline picker only renders for a conversation that
    // already exists, where the model and reasoning level are server state (see
    // updateConversationSettings); the composer's picker only renders before the first
    // send, where they are not. Separate handlers, not shared ones.
    onSwitchConversationModel: switchConversationModel,
    onSwitchConversationCombination: switchConversationCombination,
    onSwitchConversationThinkingLevel: switchConversationThinkingLevel,
    onManageModels: () => props.onOpenModelsModal?.(),
    onRefreshModels: handleRefreshModels,
    onThinkingChange: setThinkingLevel,
    onOpenDirectoryPicker: () => (showDirectoryPicker.value = true),
    onUsageNeeded: () => {
      usageWanted.value = true;
      if (hasOlder.value) void ensureNavigationHistory();
    },
  };
});

// ============ effects / watchers ============

// Sync selected model from the conversation: both when switching to an existing
// one AND when its model changes underneath us (e.g. a mid-conversation /model
// switch, which the server broadcasts on the conversation stream). Without the
// latter, the status/details would keep showing the old model after /model.
// Server-driven: applyModel, not setSelectedModel — echoing a row back into a
// PUT would loop, and while our own picker PUTs are in flight the row is
// stale, so applying it would revert the pick (see modelPutsInFlight).
//
// A conversation under way only shows its model: the composer's pick, in
// localStorage, stays for the next new conversation.
//
// A conversation saved under a model's former ID shows (and sends with) the
// ID the model has now; the server finds the model by either. Separate
// sources, so a catalog refresh that leaves that ID alone doesn't refire.
watch(
  [
    () => props.currentConversation,
    () => {
      const model = props.currentConversation?.model;
      return model && currentModelId(models.value, model);
    },
  ],
  ([conversation, model]) => {
    if (!model) return;
    if (modelPutsInFlight > 0 && conversation?.conversation_id === modelPutDraftId) return;
    if (conversationLive.value) selectedModel.value = model;
    else applyModel(model);
  },
);

// Sync the reasoning level from the conversation, the counterpart of the model
// watch above. /model can change the level mid-conversation (from the status
// readout's picker or a typed command), and the conversation's stored options
// are then the truth — without this the pills would keep showing the level the
// composer last chose locally, i.e. the switch the user just made wouldn't
// appear. Only follows a conversation that actually recorded a level: a null
// means "never set", which must not clobber the local default.
//
// Only for drafts: a conversation under way shows its level from
// settingsInEffect, leaving the composer's for the next new conversation.
watch(
  () => [props.currentConversation?.conversation_id, conversationThinkingLevel.value] as const,
  ([, level]) => {
    if (conversationLive.value) return;
    if (!level || level === thinkingLevel.value) return;
    if (!THINKING_LEVELS.some((l) => l.value === level)) return;
    setThinkingLevel(level as ThinkingLevel);
  },
  { immediate: true },
);

// Reset cwdInitialized when switching to new conversation.
watch(
  () => props.conversationId,
  (id) => {
    if (id === null) {
      cwdInitialized.value = false;
    }
  },
);

// Re-read cwd from localStorage when a quick action bumps the sync trigger.
watch(
  () => props.cwdSyncTrigger,
  (trigger) => {
    if (!trigger) return;
    const stored = storedSelectedCwd();
    if (stored) {
      selectedCwd.value = stored;
      cwdInitialized.value = true;
    }
  },
);

// Initialize a new conversation's CWD: localStorage > mostRecentCwd > server default.
// Reopened drafts are initialized from their stored cwd above.
watch(
  [() => props.mostRecentCwd, cwdInitialized],
  () => {
    if (cwdInitialized.value) return;
    const storedCwd = storedSelectedCwd();
    if (storedCwd) {
      selectedCwd.value = storedCwd;
      cwdInitialized.value = true;
      return;
    }
    if (props.mostRecentCwd) {
      selectedCwd.value = props.mostRecentCwd;
      cwdInitialized.value = true;
      return;
    }
    const defaultCwd = window.__SHELLEY_INIT__?.default_cwd || "";
    if (defaultCwd) {
      selectedCwd.value = defaultCwd;
      cwdInitialized.value = true;
    }
  },
  { immediate: true },
);

// Refresh both catalogs independently; a failed lookup is not evidence of an empty catalog.

// A rediscovery POST is in flight. Its response is authoritative: catalog
// changes announced meanwhile wait for it (modelsChangedDuringRefresh), then
// one GET reconciles, so a snapshot read mid-discovery cannot overtake it.
const refreshingModels = ref(false);
let modelsChangedDuringRefresh = false;
async function loadModels(
  refresh = false,
  pending?: ReturnType<typeof api.getModelsWithDiscovery>,
  keepCatalog = false,
) {
  const request = ++modelRequest;
  if (!keepCatalog) modelLookup.value = "loading";
  try {
    const result = pending
      ? await pending
      : refresh
        ? await api.getModelsWithDiscovery(true)
        : await retryModelLookup(
            () => api.getModelsWithDiscovery(),
            () => request === modelRequest,
          );
    if (request !== modelRequest) return;
    models.value = result.models;
    discoveryIncomplete.value = result.incomplete;
    modelLookup.value = "ok";
    if (window.__SHELLEY_INIT__) {
      if (!result.incomplete) window.__SHELLEY_INIT__.models = result.models;
      window.__SHELLEY_INIT__.model_discovery_incomplete = result.incomplete;
    }
  } catch (err) {
    if (request !== modelRequest) return;
    if (!keepCatalog) modelLookup.value = "failed";
    console.error("Failed to load models:", err);
  }
}
async function loadProviders() {
  const request = ++providerRequest;
  providerLookup.value = "loading";
  try {
    const providers = await retryModelLookup(
      () => modelProvidersApi.list(),
      () => request === providerRequest,
    );
    if (request !== providerRequest) return;
    providerIds.value = providers.map((provider) => provider.provider_id);
    providerLookup.value = "ok";
  } catch (err) {
    if (request !== providerRequest) return;
    providerLookup.value = "failed";
    console.error("Failed to load model providers:", err);
  }
}
function reloadModels() {
  if (refreshingModels.value) modelsChangedDuringRefresh = true;
  else return loadModels();
}
async function rediscoverModels(pending?: ReturnType<typeof api.getModelsWithDiscovery>) {
  refreshingModels.value = true;
  try {
    await (pending ? loadModels(true, pending) : Promise.all([loadModels(true), loadProviders()]));
  } finally {
    refreshingModels.value = false;
    if (modelsChangedDuringRefresh) {
      modelsChangedDuringRefresh = false;
      // A failed reconciliation keeps a successful refresh's catalog.
      void loadModels(false, undefined, modelLookup.value === "ok");
    }
  }
}
async function handleRefreshModels() {
  if (refreshingModels.value) return;
  await rediscoverModels();
}
watch(
  modelAvailability,
  (state) => {
    if (state !== "incomplete" || refreshingModels.value) return;
    const pending = automaticModelRediscovery();
    if (pending) void rediscoverModels(pending);
  },
  { immediate: true },
);
// App bumps the trigger on each stream connection's opening frame, which the
// server sends after subscribing, so the first read cannot miss a change
// broadcast before the subscription; until then the bootstrap catalog stands.
watch(
  () => props.modelsRefreshTrigger,
  (trigger) => {
    if (!trigger) return;
    void reloadModels();
    void loadProviders();
  },
  { immediate: true },
);

// Keep the picker honest about availability. A model id can go stale two
// ways: it was persisted in localStorage while the integrations were healthy,
// or the catalog shrank under us (integration detached, refresh returned
// fewer models). Displaying a stale id invites the user to send it, and the
// server then rejects it with a confusing "Unsupported model" naming a model
// they never chose — the same class of bug as the old hardcoded fallback.
// Clear the selection so the picker reads "No model available" and the send
// guard blocks locally with setup advice.
watch(
  () => props.conversationId,
  () => {
    modelBlocked.value = false;
  },
);
watch(modelAvailability, (state) => {
  if (state === "ready") modelBlocked.value = false;
});
watch(
  [readyModelIds, providerIds, modelLookup, discoveryIncomplete],
  ([ready, providers]) => {
    // A conversation under way keeps its model; the server names the
    // problem if it's gone.
    if (conversationLive.value || modelLookup.value !== "ok") return;
    // A pick saved under the model's former ID moves to its current one.
    const current = currentModelId(models.value, selectedModel.value);
    if (canSendWithModel(current, ready, providers)) {
      if (current !== selectedModel.value) {
        if (discoveryIncomplete.value) selectedModel.value = current;
        else applyModel(current);
      }
      return;
    }
    if (selectedModel.value.startsWith("provider:")) {
      return;
    }
    if (discoveryIncomplete.value && selectedModel.value) return;
    // Prefer the server's default (or any ready model) over showing nothing,
    // so a mere catalog reshuffle doesn't strand the composer.
    const next = pickReadyModel(models.value);
    if (discoveryIncomplete.value) selectedModel.value = next;
    else applyModel(next);
  },
  { immediate: true },
);

// Fetch tool registry once.
onMounted(() => {
  api
    .getTools()
    .then((r) => (availableTools.value = r.tools))
    .catch(() => {});
});

// Generation bump -> reset context window state.
watch(
  [
    () => props.currentConversation?.current_generation,
    () => props.currentConversation?.conversation_id,
  ],
  () => {
    const gen = props.currentConversation?.current_generation;
    const id = props.currentConversation?.conversation_id ?? null;
    if (gen === undefined || id === null) {
      lastGeneration = null;
      return;
    }
    const prev = lastGeneration;
    lastGeneration = { id, gen };
    if (prev && prev.id === id && gen > prev.gen) {
      contextWindowSize.value = 0;
      if (props.conversationId) messageStore.setContextWindowSize(props.conversationId, 0);
    }
  },
  { immediate: true },
);

// Mobile media query.
const mobileMq = window.matchMedia("(max-width: 767px)");
const onMobileChange = (e: MediaQueryListEvent) => {
  if (showDiffViewer.value) rememberDiffSelection();
  isMobile.value = e.matches;
};
mobileMq.addEventListener("change", onMobileChange);

// Favicon working indicator.
watch(
  currentActivity,
  (busy) => {
    // The completion notification is best-effort: a sleeping/backgrounded tab
    // can miss it. The conversation's authoritative working state is also
    // restored by the stream/list-patch path, so derive both transitions here.
    setFaviconStatus(busy ? "working" : "ready");
  },
  { immediate: true },
);

// ---- conversation switch: hydrate + subscribe ----
let unsubStore: (() => void) | null = null;
let unsubTransient: (() => void) | null = null;
let unsubBtw: (() => void) | null = null;
let storeSyncFrame: number | null = null;
let messagesNeedSync = false;
let transientNeedsSync = false;

function scheduleStoreSync(focusedId: string, transient: boolean): void {
  if (transient) transientNeedsSync = true;
  else messagesNeedSync = true;
  if (storeSyncFrame !== null) return;
  storeSyncFrame = requestAnimationFrame(() => {
    storeSyncFrame = null;
    const syncMessages = messagesNeedSync;
    const syncTransient = transientNeedsSync;
    messagesNeedSync = false;
    transientNeedsSync = false;
    if (syncMessages) syncFromStore(focusedId);
    if (syncTransient) syncTransientFromStore(focusedId);
  });
}

function teardownSubscriptions() {
  if (storeSyncFrame !== null) cancelAnimationFrame(storeSyncFrame);
  storeSyncFrame = null;
  messagesNeedSync = false;
  transientNeedsSync = false;
  unsubStore?.();
  unsubTransient?.();
  unsubBtw?.();
  unsubStore = null;
  unsubTransient = null;
  unsubBtw = null;
}

watch(
  [() => props.conversationId, () => props.scrollToBottomTrigger ?? 0],
  ([id, scrollToBottomTrigger]) => {
    const conversationChanged = !conversationWatchInitialized || id !== currentConversationId;
    const explicitlySelected =
      conversationWatchInitialized && scrollToBottomTrigger !== lastScrollToBottomTrigger &&
      props.questionTarget?.id !== id;
    conversationWatchInitialized = true;
    lastScrollToBottomTrigger = scrollToBottomTrigger;

    // Selecting the already-open row is still an explicit request for its
    // latest content. Avoid tearing down subscriptions or reloading it.
    if (!conversationChanged) {
      if (explicitlySelected && id) requestCurrentConversationBottom();
      return;
    }

    currentConversationId = id;
    generationChunkAnchors.clear();
    hasOlder.value = false;
    loadingOlder.value = false;
    navigationLoad = null;
    olderPageFailed = false;
    olderPageError.value = null;
    pendingReadingAnchor = null;
    resumingInterrupted.value = false;
    followExplicitSelectionToBottom = explicitlySelected;
    suppressExplicitSelectionClamp = explicitlySelected;
    stopSavedBottomRestoration();
    pendingScroll = id ? (explicitlySelected ? null : loadScroll()) : undefined;
    teardownSubscriptions();
    // An annotation view belongs to the image it was opened from; switching
    // conversations leaves it stranded.
    closeImageComment();
    closeMarkdownDoc();
    clearConversationLoading();
    // Reset scroll bookkeeping so state from the previous conversation can't
    // leak across the switch. lastListHeight/clampBudget are especially
    // important: the observer re-attach (watch on the recreated .messages-list)
    // fires an initial ResizeObserver callback, and a stale lastListHeight from
    // a taller previous conversation would inject a spurious clampBudget that
    // could swallow the user's first genuine scroll-up. atBottom defaults to
    // true because a freshly loaded conversation renders pinned to the bottom.
    lastListHeight = 0;
    clampBudget = 0;
    lastContainerHeight = 0;
    sentinelAtBottom = true;
    inferredScrollUpAt = -Infinity;
    inferredScrollUpDelta = 0;
    lastScrollGestureAt = -Infinity;
    pressActive = false;
    lastScrollEventAt = -Infinity;
    atBottom = true;
    // Per-message memo caches are keyed by message_id, which is globally
    // unique, so stale entries are never *wrong* — they'd just accumulate for
    // every conversation visited in the session. Drop them on the switch.
    clearConversationViewCache();
    timestampCache.clear();
    clearUsageCaches();
    usageWanted.value = false;
    // Tail-first mounting is per conversation: cancel the old sweep and mount
    // everything until the new load primes a fresh floor.
    resetTailFirst();
    expandedCarriedBands.clear();
    if (!id) {
      messages.value = [];
      btwExchanges.value = [];
      contextWindowSize.value = 0;
      toolProgress.value = {};
      streamingText.value = "";
      streamingThinking.value = "";
      agentWorking.value = false;
      resumingInterrupted.value = false;
      if (loadingProgressDelay) {
        clearTimeout(loadingProgressDelay);
        loadingProgressDelay = null;
      }
      showLoadingProgressUI.value = false;
      loadingProgress.value = null;
      loadingFlag = false;
      loading.value = false;
      return;
    }
    const focusedId = id;
    unsubBtw = btwStore.subscribe(focusedId, () => syncBtwFromStore(focusedId));
    syncBtwFromStore(focusedId);
    void btwStore.hydrate(focusedId).catch((err) => {
      console.error("Failed to load BTW exchanges:", err);
    });
    messageStore.resetTransient(focusedId);
    const initialTransient = messageStore.getTransient(focusedId);
    agentWorking.value = initialTransient.agentWorking;
    toolProgress.value = {};
    streamingText.value = "";
    streamingThinking.value = "";

    unsubStore = messageStore.subscribe(focusedId, () => scheduleStoreSync(focusedId, false));
    unsubTransient = messageStore.subscribeTransient(focusedId, (working) => {
      // A hidden tab may not get another frame until it is visible again.
      // Update the busy state (and favicon) without waiting for a redraw.
      if (working !== undefined && focusedId === currentConversationId)
        agentWorking.value = working;
      scheduleStoreSync(focusedId, true);
    });

    // A draft conversation has no server-side messages by definition: it only
    // carries composer text. Never spin or hit the network for it — that path
    // could strand the spinner forever if the fetch stalls or a switch race
    // trips loadMessages' isCurrent() early-return before `loading` is cleared.
    // Show its (empty) message list + composer immediately.
    if (props.currentConversation?.is_draft) {
      messages.value = messageStore.peek(focusedId)?.messages ?? [];
      loadingFlag = false;
      loading.value = false;
      if (loadingProgressDelay) {
        clearTimeout(loadingProgressDelay);
        loadingProgressDelay = null;
      }
      showLoadingProgressUI.value = false;
      loadingProgress.value = null;
      return;
    }

    // Decide the loading state SYNCHRONOUSLY before kicking off the async
    // load. Otherwise `loading` stays false (its value from the previous
    // conversation) while loadMessages awaits messageStore.hydrate(), so the
    // template renders the "Send a message to start the conversation"
    // empty-state over a conversation that clearly has history — a multi-second
    // flash on cold loads. If we already have messages in memory we show
    // them immediately, in this same flush (no spinner: loadMessages applies
    // them synchronously and tail-first mounting bounds the rows); otherwise
    // show the spinner until loadMessages resolves, so the empty-state only
    // appears for genuinely empty conversations.
    const hot = messageStore.peek(focusedId);
    loading.value = !hot?.messages.length || (pendingScroll != null &&
      (pendingReadingAnchor ? !hasAnchorInMessages(hot.messages, pendingReadingAnchor) : !hot.hasFullHistory));
    transcriptLoad.value = loadMessages(focusedId);
  },
  { immediate: true },
);

// A promoted draft keeps the same conversation id, so the switch watcher above
// does not run again. Fetch the complete history once its row changes from
// draft to real conversation; this captures the persisted system prompt as
// well as the streamed user message.
watch(
  () => [props.conversationId, props.currentConversation?.is_draft] as const,
  ([id, isDraft], [previousID, wasDraft]) => {
    if (id && id === previousID && wasDraft === true && isDraft === false) {
      transcriptLoad.value = loadMessages(id);
    }
  },
);

// draftConvId mirror.
watch(
  () => [props.conversationId, props.currentConversation?.is_draft] as const,
  ([id, isDraft]) => {
    if (id !== draftConvId && (id == null || id !== lazyDraftId.value)) {
      // Start a trailing save while the mirrors still identify the old
      // composer; never let its debounce later write into the newly viewed one.
      draftAutosave.flush();
      // Text waiting behind a save in flight follows it to its conversation.
      const waiting = draftAutosave.reset();
      if (waiting !== null && draftConvId) saveLeftBehind(draftConvId, waiting);
      sentFrom = null;
      draftSessionVersion++;
      if (id == null) newDraftSessionVersion++;
      inflightCreate = null;
      inflightDraft = null;
    }
    draftConvId = id;
  },
  { flush: "sync" },
);

// Genuine navigation ends a lazy-draft session.
watch([() => props.conversationId, lazyDraftId], () => {
  if (lazyDraftId.value && props.conversationId !== lazyDraftId.value) lazyDraftId.value = null;
});

// The session (conversation id) we last seeded the composer for. Guards
// against re-seeding on echoes (e.g. new messages, or the row echoing an older
// save), which would wipe in-progress local edits. "" sentinel != any real
// id and != the null new-view session, so the first run always seeds.
let lastSeededSession: string | null | undefined = undefined;
// The exact value we last programmatically wrote into the composer. Lets the
// reconcile watch tell an untouched seeded composer (safe to re-seed on a
// server echo) from one the user has since edited (must not clobber).
let lastSeededValue = "";
// Composer text that may hold a secret, so isn't saved, by session: kept in
// this tab only, for coming back to a conversation.
const unsavedComposers = new Map<string | null, { value: string; saved: string }>();
// Sent text isn't to come back.
function forgetUnsaved(session: string | null, text: string) {
  if (unsavedComposers.get(session)?.value.trim() === text.trim()) unsavedComposers.delete(session);
}

// Initialize the composer from the conversation row when switching
// conversations, and follow the row's text as other tabs and devices change
// it. Every conversation reconciles the server copy with the localStorage
// mirror via draft_updated_at; the new-conversation view has only the mirror.
//
// reconcileComposerDraft() is the pure, unit-tested core; it returns null when
// the composer must be left untouched (same session, would clobber live
// keystrokes) — the guard that fixes the Safari "cursor jumps to end / text
// rewritten as I type" bug on slow networks (out-of-order autosave echoes).
watch(
  [
    () => props.conversationId,
    () => props.currentConversation?.is_draft,
    () => props.currentConversation?.draft,
    () => props.currentConversation?.draft_updated_at,
    lazyDraftId,
    // A new message or queued one may be text leaving another tab's composer,
    // one this composer picked up from the shared mirror (see messagesOnly).
    () => messages.value.at(-1)?.sequence_id,
    () => props.currentConversation?.queued_messages,
  ],
  ([id, isDraft, draft, updatedAt, lazyId], prev) => {
    perfCount("chat.draftReconcileWatch");
    const sessionId = props.conversationId ?? null;
    // Leaving a session (not just its draft being created) keeps its text
    // that may hold a secret, for coming back to.
    if (
      lastSeededSession !== undefined &&
      lastSeededSession !== sessionId &&
      !(sessionId !== null && sessionId === lazyDraftId.value) &&
      composerText !== draftText
    ) {
      unsavedComposers.set(lastSeededSession, { value: composerText, saved: draftText });
    }
    const cached = loadCachedDraft(sessionId);
    const serverDraft = draft || "";
    const serverUpdatedAt = updatedAt || "";
    // The row flipping is_draft true->false in place, its text gone, is the
    // draft being sent.
    const [prevId, prevIsDraft, prevDraft, prevUpdatedAt, prevLazyId] = prev ?? [];
    const promotedFrom =
      prev && id === prevId && prevIsDraft === true && isDraft === false && !draft
        ? prevDraft || ""
        : null;
    const result = reconcileComposerDraft({
      conversationId: sessionId,
      lazyDraftId: lazyDraftId.value,
      isDraft: !!isDraft,
      serverDraft,
      serverUpdatedAt,
      syncedAt: sessionId !== null && sessionId === draftConvId ? draftSyncedAt : "",
      cached,
      ownsPending: sessionId !== null && ownSends.has(sessionId),
      promotedFrom,
      messagesOnly:
        !!prev &&
        id === prevId &&
        isDraft === prevIsDraft &&
        draft === prevDraft &&
        updatedAt === prevUpdatedAt &&
        lazyId === prevLazyId,
      composerValue: composerText,
      lastSeededSession,
      lastSeededValue,
    });
    if (result !== null) applyReconciled(result, sessionId, cached);
    // The composer holds the server's text: in sync with this version of it,
    // which saving again would not change. (A save waiting may be of the same
    // text over a newer one this echo predates.)
    if (
      sessionId !== null &&
      sessionId === draftConvId &&
      lastSeededSession === sessionId &&
      draftText === serverDraft &&
      !draftAutosave.pending()
    ) {
      draftAutosave.observe(serverDraft);
      syncedWithServer(sessionId, serverDraft, serverUpdatedAt);
    }
  },
  { immediate: true },
);

// The focused composer holds text the server has at stamp. Idle, it follows
// the text edited elsewhere from now on, as if seeded with it. A mirror of the
// same text moves to the stamp too; one that differs is another tab's typing
// the server hasn't acknowledged, which stays ahead.
function syncedWithServer(id: string, text: string, stamp: string) {
  if (compareStamps(stamp, draftSyncedAt) > 0) draftSyncedAt = stamp;
  if (lastSeededSession === id && composerText === draftText) lastSeededValue = text;
  const mirror = loadCachedDraft(id);
  if (mirror && !mirror.pending && mirror.value === text) rebaseCachedDraft(id, draftSyncedAt);
}

function applyReconciled(
  result: ComposerReconcileResult,
  sessionId: string | null,
  cached: CachedDraft | null,
) {
  // Entering a session restores even a pending entry (reload mid-send). Unless
  // the send is this tab's own (still in flight while we navigated away and
  // back), it died with its page: the text is a plain draft again, or later
  // echoes would treat it as departing and clear the composer.
  if (lastSeededSession !== sessionId && cached?.pending && !ownSends.has(sessionId ?? "")) {
    saveCachedDraft(sessionId, cached.value, cached.basedOn);
  }
  draftSyncedAt = result.draftSyncedAt;
  // Keeping the composer's text keeps what isn't saved of it unsaved.
  let seed = {
    value: result.value,
    saved: result.value === composerText ? draftText : result.value,
  };
  const kept = lastSeededSession !== sessionId ? unsavedComposers.get(sessionId) : undefined;
  unsavedComposers.delete(sessionId);
  if (kept?.saved === result.value) seed = kept;
  seedComposer(seed.value, seed.saved);
  // Text not saved counts as an edit, which echoes leave alone.
  lastSeededValue = seed.saved;
  lastSeededSession = result.seededSession;
}
watch([() => props.conversationId, selectedCwd], () => reportComposer(draftText), {
  immediate: true,
});

// Reconnect nonce -> re-fetch focused conversation.
watch(
  () => props.reconnectNonce,
  (nonce) => {
    if (nonce === 0) return;
    if (!props.conversationId) return;
    olderPageFailed = false;
    transcriptLoad.value = loadMessages(props.conversationId);
    void btwStore.hydrate(props.conversationId).catch((err) => {
      console.error("Failed to refresh BTW exchanges:", err);
    });
  },
);

const bookmarkletStatusKey = computed(() =>
  bookmarkletTracing.value
    ? "bookmarkletTracking"
    : bookmarkletLinked.value
      ? "bookmarkletLinkedTo"
      : "bookmarkletOpenedFrom",
);
const bookmarkletHost = computed(() =>
  bookmarkletPage.value ? new URL(bookmarkletPage.value.url).host : "",
);
// Text from the bookmarklet's page: the page itself, then picked elements.
// Any page can send it, even by a link to Shelley, so it isn't saved as a
// draft until the user edits it or starts a recording, here or by letting the
// page's site start them.
watch(
  bookmarkletInserts,
  (inserts) => {
    if (!inserts.length) return;
    bookmarkletInserts.value = [];
    for (const text of inserts) appendToComposer(text, false);
  },
  { immediate: true },
);

// Trigger: open diff viewer.
watch(
  () => props.openDiffViewerTrigger,
  (trigger) => {
    if (trigger && trigger > 0) openWorkspaceReview("diff");
  },
);
// Trigger: open git graph.
watch(
  () => props.openGitGraphTrigger,
  (trigger) => {
    if (trigger && trigger > 0) openChatGraph();
  },
);
// Trigger: open terminal.
watch(
  () => props.openTerminalTrigger,
  (trigger) => {
    if (!trigger || trigger <= 0) return;
    openInAppTerminal();
  },
);

// Navigate to next/previous user message when trigger changes.
watch(
  () => props.navigateUserMessageTrigger,
  (trigger) => {
    if (!trigger || !messagesContainerRef.value) return;
    const container = messagesContainerRef.value;
    const userMessageEls = container.querySelectorAll(".message-user");
    if (userMessageEls.length === 0) return;
    const direction = trigger > 0 ? 1 : -1;
    const containerRect = container.getBoundingClientRect();
    const viewportTop = containerRect.top;
    let closestIdx = -1;
    let closestDist = Infinity;
    userMessageEls.forEach((el, i) => {
      const rect = el.getBoundingClientRect();
      const dist = Math.abs(rect.top - viewportTop);
      if (dist < closestDist) {
        closestDist = dist;
        closestIdx = i;
      }
    });
    let targetIdx = closestIdx + direction;
    if (direction === 1 && closestIdx >= 0) {
      const rect = userMessageEls[closestIdx].getBoundingClientRect();
      if (rect.top > viewportTop + 50) targetIdx = closestIdx;
    }
    targetIdx = Math.max(0, Math.min(targetIdx, userMessageEls.length - 1));
    const targetEl = userMessageEls[targetIdx] as HTMLElement;
    markUserScrolledUp();
    targetEl.scrollIntoView({ behavior: "smooth", block: "start" });
    highlightMessage(targetEl);
  },
);

function highlightMessage(targetEl: HTMLElement) {
  if (highlightTimeout) {
    clearTimeout(highlightTimeout);
    highlightTimeout = null;
  }
  targetEl.classList.remove("message-highlight");
  void targetEl.offsetWidth;
  targetEl.classList.add("message-highlight");
  const removeHighlight = () => {
    targetEl.classList.remove("message-highlight");
    if (highlightTimeout) {
      clearTimeout(highlightTimeout);
      highlightTimeout = null;
    }
  };
  targetEl.addEventListener("animationend", removeHighlight, { once: true });
  highlightTimeout = window.setTimeout(removeHighlight, 2000);
}

// Scroll to and highlight a message, mounting its chunk and expanding its
// carried band first if need be.
async function jumpToMessage(messageId: string, source?: GraphSource, question = false) {
  const toolUseId = source?.toolUseId;
  if (toolUseId ? !chunkTargetIndex().byTool.has(toolUseId) : !messages.value.some((msg) => msg.message_id === messageId)) {
    const id = currentConversationId;
    if (!(await ensureNavigationHistory(false))) return false;
    if (id !== currentConversationId) return false;
  }
  let pending = revealChunkTarget(toolUseId ? { toolUseId } : { messageId });
  const band = chunkTargetIndex().bandByMessage.get(messageId);
  if (band && !expandedCarriedBands.has(band)) {
    expandedCarriedBands.add(band);
    pending = true;
  }
  if (pending) await nextTick();
  const container = messagesContainerRef.value;
  if (!container) return false;
  const selector = toolUseId
    ? `.toc-tool-anchor[data-tool-use-id="${CSS.escape(toolUseId)}"]`
    : `[data-message-id="${CSS.escape(messageId)}"]${source ? " .bash-tool" : ""}`;
  let el = container.querySelector<HTMLElement>(selector);
  if (toolUseId && el) {
    el.dispatchEvent(new Event("mount-tool"));
    await nextTick();
    el = el.nextElementSibling as HTMLElement | null;
  }
  if (!el) return false;
  if (source) {
    el.dispatchEvent(new Event("expand-tool"));
    await nextTick();
  }
  // A message already in full view only needs the highlight. Scrolling to it
  // would not move, and marking the user scrolled up would then stop
  // following new messages with nothing to undo it.
  const view = container.getBoundingClientRect();
  const rect = el.getBoundingClientRect();
  const tallQuestion = question && rect.height > view.height;
  const end = tallQuestion && el.querySelector<HTMLElement>(".waiting-on-you");
  const visible = end ? end.getBoundingClientRect() : rect;
  if (visible.top < view.top || visible.bottom > view.bottom) {
    markUserScrolledUp();
    const block = tallQuestion ? "end" : source && rect.height > view.height ? "start" : "center";
    (end || el).scrollIntoView({ behavior: "smooth", block });
  }
  highlightMessage(el);
  return true;
}

// Match the native SubagentTool navigation path: no document reload.
function onConversationLinkClick(event: MouseEvent) {
  if (
    event.defaultPrevented ||
    event.button !== 0 ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey
  )
    return;
  const link =
    event.target instanceof Element ? event.target.closest<HTMLAnchorElement>("a[href]") : null;
  if (!link || link.hasAttribute("download")) return;
  const url = new URL(link.href, window.location.href);
  if (url.origin !== window.location.origin || !/^\/c\/[^/]+\/?$/.test(url.pathname)) return;
  event.preventDefault();
  window.history.pushState({}, "", url.pathname + url.search + url.hash);
  window.dispatchEvent(new PopStateEvent("popstate"));
}

const messageLinkNavigation = ref(0);
function onMessageLinkNavigation() {
  appliedMessageLink = "";
  messageLinkNavigation.value++;
}
onMounted(() => window.addEventListener("popstate", onMessageLinkNavigation));
onUnmounted(() => window.removeEventListener("popstate", onMessageLinkNavigation));

// Search citations link to full message IDs, independent of the optional TOC.
let appliedMessageLink = "";
watch(
  [() => props.conversationId, messages, loading, messageLinkNavigation],
  async () => {
    const id = new URLSearchParams(window.location.search).get("message_id");
    const key = `${props.conversationId}:${id}`;
    if (
      !id ||
      window.location.hash ||
      loading.value ||
      key === appliedMessageLink ||
      (!hasOlder.value && !messages.value.some((m) => m.message_id === id))
    )
      return;
    appliedMessageLink = key;
    await nextTick();
    if (!(await jumpToMessage(id))) appliedMessageLink = "";
  },
  { flush: "post" },
);

// The question can predate the loaded tail after background updates.
let openedQuestion: typeof props.questionTarget;
watch(
  [() => props.questionTarget, transcriptLoad],
  async ([target, load], _, onCleanup) => {
    if (!target || target === openedQuestion || target.id !== currentConversationId) return;
    let cancelled = false;
    onCleanup(() => { cancelled = true; });
    // A warm cache can suppress the spinner before the new transcript is applied.
    await load;
    if (cancelled || target.id !== currentConversationId) return;
    const find = () => messages.value.find((m) =>
      m.conversation_id === target.id && m.sequence_id === target.sequence,
    );
    if (!find() && hasOlder.value) await ensureNavigationHistory(false);
    await nextTick();
    const question = find();
    if (!cancelled && question && target.id === currentConversationId && target === props.questionTarget) {
      if (await jumpToMessage(question.message_id, undefined, true)) openedQuestion = target;
    }
  },
  { flush: "post", immediate: true },
);

// Auto-scroll after DOM updates (mirrors the useLayoutEffect).
watch(
  [messages, loading, streamingText, streamingThinking, liveExchangeTurns],
  () => {
    if (loading.value) return;
    nextTick(() => {
      const wasCatchingUp = catchingUp;
      catchingUp = false;
      const pending = pendingScroll;
      // A saved reading position waits for the history: against an empty
      // list it would clamp to the top, which reads as the bottom, and
      // following the bottom would then carry it away as the history lands.
      if (pending != null && messages.value.length === 0) return;
      if (pending !== undefined) {
        pendingScroll = undefined;
        if (pending != null) {
          const container = messagesContainerRef.value;
          if (container) {
            if (pendingReadingAnchor) {
              const anchor = pendingReadingAnchor;
              pendingReadingAnchor = null;
              markUserScrolledUp();
              void restoreAnchor(container, anchor);
              return;
            }
            container.scrollTop = pending;
            // Only treat a restored position as "user scrolled away" when it's
            // not already near the bottom. Restoring a saved position that sits
            // at the bottom must keep auto-scroll armed and the button hidden,
            // otherwise following conversations silently stops (React parity).
            const nearBottom = container.scrollHeight - pending - container.clientHeight < 100;
            userScrolled = !nearBottom;
            atBottom = nearBottom;
            showScrollToBottom.value = !nearBottom;
          }
        } else {
          // Restoring to the bottom (saved sentinel or a brand-new conversation).
          // Set atBottom eagerly rather than waiting for the IntersectionObserver
          // to fire, so a save triggered during the switch window (e.g.
          // beforeunload/visibilitychange) can't persist a stale non-bottom
          // offset for a conversation that is actually pinned to the bottom.
          atBottom = true;
          scrollToBottom();
        }
        return;
      }
      // A streaming update must not re-pin before the touch's scroll event.
      if (!userScrolled && !wasCatchingUp && !touchScrolling) scrollToBottom();
    });
  },
  { flush: "post" },
);

// ---- scroll listeners + ResizeObserver ----
let scrollSaveTimer: number | null = null;
let ro: ResizeObserver | null = null;
let bottomObserver: IntersectionObserver | null = null;
// Older history loads whenever the top of the loaded list comes within this
// distance of the viewport, scrolling or not, so reaching the top never
// strands the reader.
const OLDER_PREFETCH_PX = 2400;
let topObserver: IntersectionObserver | null = null;
let topSentinelNear = false;
let lastObservedScrollTop = 0;
// Last observed heights of the message list and container, read for free from
// the ResizeObserver entries' contentRect (no forced layout). When the list
// shrinks — or the container grows (composer resizing, panels opening) — the
// browser clamps scrollTop down, which is indistinguishable from a user
// scroll-up if you only watch scrollTop. content-visibility:auto makes this
// routine: off-screen chunks swap their estimated height for the real one as
// they lay out, so scrollHeight (and the max scrollTop) keeps changing.
// Misreading those clamps as scroll-ups wrongly disarmed auto-follow and left
// the scroll-to-bottom button stranded (GitHub #245). The ResizeObserver fires
// before the clamp's scroll event, so it hands handleScroll a pixel budget to
// discount; when a forced reflow flushes the clamp first instead, the
// ResizeObserver retroactively undoes the misread (see inferredScrollUpAt).
// (lastListHeight/clampBudget are declared with atBottom near the top of
// setup: the immediate conversationId watch resets them, and a `let` in TDZ
// there would throw during setup and strand the composer disabled.)

function handleScroll() {
  loadOlderIfNearTop();
  const container = messagesContainerRef.value;
  if (!container) return;
  perfCount("chat.handleScroll");
  lastScrollEventAt = performance.now();
  if (touchScrolling && container.scrollTop !== touchStartScrollTop) touchMoved = true;
  if (pressActive && container.scrollTop !== lastObservedScrollTop) pressScrolled = true;
  let upwardDelta = lastObservedScrollTop - container.scrollTop;
  // Discount any scrollTop drop the ResizeObserver already attributed to a
  // list shrink (a layout clamp, not a gesture).
  if (upwardDelta > 0 && clampBudget > 0) {
    const absorbed = Math.min(upwardDelta, clampBudget);
    upwardDelta -= absorbed;
    clampBudget -= absorbed;
  }
  const switchingConversation = pendingScroll !== undefined;
  const guardedLayoutShift =
    upwardDelta > 0 && suppressExplicitSelectionClamp && !userScrollGestureActive();
  if (switchingConversation || guardedLayoutShift) {
    // Replacing one transcript with another clamps the shared scroll container
    // before the pending destination is applied. Likewise, lazy renderers can
    // change height just after an explicit open. Neither is a user scroll.
    clampBudget = 0;
    lastObservedScrollTop = container.scrollTop;
    if (guardedLayoutShift) scrollToBottom();
    return;
  }
  // Even a small upward touch movement releases a pin re-armed mid-gesture.
  if (
    bottomPinActive &&
    upwardDelta > 0 &&
    (upwardDelta >= BOTTOM_PIN_SCROLL_RELEASE_DELTA || touchScrolling)
  ) {
    stopBottomPin();
  }
  // An upward delta this large, after clamp accounting, is unambiguously a
  // gesture: clampBudget has already absorbed the pixels the ResizeObserver
  // attributed to a list shrink or container growth, so what remains is not
  // explained by layout. (Clamps themselves can far exceed this — a 1200px list
  // shrink is ordinary — which is why the discounting above has to come first.)
  // Acting on it immediately matters because the observer is async — if the list
  // grows in the same task, the ResizeObserver's follow-the-bottom branch runs
  // while sentinelAtBottom is still stale-true and yanks the reader back down
  // (measured: scrollTop 0 -> 1607). The wheel/touch handlers only cover this
  // while the bottom pin is active, so they are not a substitute.
  const definitelyGesture = userScrollGestureActive() || upwardDelta > BOTTOM_SENTINEL_MARGIN_PX;
  const prefetchMargin = Math.max(2400, container.clientHeight * 3);
  if (
    hasOlder.value &&
    !loadingOlder.value &&
    !olderPageFailed &&
    !loading.value &&
    !bottomPinActive &&
    upwardDelta > 0 &&
    container.scrollTop < prefetchMargin &&
    (definitelyGesture || userScrolled)
  ) {
    void loadOlder();
  }
  if (!bottomPinActive && upwardDelta > 0 && (!sentinelAtBottom || definitelyGesture)) {
    // Below the gesture threshold, only act when the bottom sentinel has
    // actually left the near-bottom zone. While it still intersects we are
    // following the conversation, and the
    // IntersectionObserver reports only *changes*, so it will not fire again:
    // showing the button here would strand it visible with the container
    // sitting at the bottom, and disarming auto-follow here would silently
    // stop streaming from following. Sub-margin drops are routine —
    // content-visibility:auto chunks swapping estimated for real heights clamp
    // scrollTop by a few pixels. sentinelAtBottom comes from the observer, so
    // testing it costs no forced layout (reading scrollHeight here would lay
    // out every off-screen chunk and stall the main thread).
    //
    // A genuine gesture that outruns the observer is still handled: the wheel
    // and touchstart handlers release the pin synchronously, and the observer
    // shows the button a frame later when the sentinel leaves the margin.
    //
    // Record the inference so the container ResizeObserver can undo it if a
    // growth report arrives that explains this drop as a layout clamp.
    const now = performance.now();
    inferredScrollUpDelta =
      now - inferredScrollUpAt < CLAMP_MISREAD_UNDO_WINDOW_MS
        ? inferredScrollUpDelta + upwardDelta
        : upwardDelta;
    inferredScrollUpAt = now;
    if (userScrollGestureActive()) markUserScrolledUp();
    else inferUserScrolledUp();
  }
  // A layout clamp emits its scroll event synchronously right after the resize
  // that caused it, so any unconsumed budget now is stale; drop it so it can't
  // silently absorb a later genuine scroll-up.
  clampBudget = 0;
  lastObservedScrollTop = container.scrollTop;
  if (scrollSaveTimer) clearTimeout(scrollSaveTimer);
  scrollSaveTimer = window.setTimeout(() => {
    if (!loadingFlag) saveScroll(container.scrollTop, true);
  }, hasOlder.value ? 350 : 100);
}

function setupScrollObservers() {
  const container = messagesContainerRef.value;
  if (!container) return;
  lastObservedScrollTop = container.scrollTop;
  container.addEventListener("scroll", handleScroll);
  container.addEventListener("wheel", handleBottomPinWheel, { passive: true });
  container.addEventListener("touchstart", handleBottomPinTouch, { passive: true });
  container.addEventListener("touchend", handleScrollTouchEnd, { passive: true });
  container.addEventListener("touchcancel", handleScrollTouchCancel, { passive: true });
  container.addEventListener("pointerdown", handleScrollPointerDown, { passive: true });
  window.addEventListener("pointerup", handleScrollPointerUp, { passive: true });
  window.addEventListener("pointercancel", handleScrollPointerCancel, { passive: true });
  topObserver = new IntersectionObserver(
    (entries) => {
      topSentinelNear = entries[entries.length - 1]?.isIntersecting ?? false;
      loadOlderIfNearTop();
    },
    { root: container, rootMargin: `${OLDER_PREFETCH_PX}px 0px 0px 0px` },
  );
  watch(
    topSentinelRef,
    (sentinel) => {
      topObserver?.disconnect();
      topSentinelNear = false;
      if (sentinel) topObserver?.observe(sentinel);
    },
    { immediate: true, flush: "post" },
  );
  bottomObserver = new IntersectionObserver(
    (entries) => {
      // Reports that pile up while delivery lags arrive together, oldest
      // first. Only the newest says where the list is.
      const entry = entries[entries.length - 1];
      const nearBottom = entry?.isIntersecting ?? false;
      sentinelAtBottom = nearBottom;
      // A report is observed a frame after the scroll it describes, and
      // delivered a while later. A return to the bottom observed before the
      // user's latest scroll-up is stale: the scroll-up stands, and if it left
      // the near-bottom zone a newer report says so.
      const observedAt = entry?.time ?? Infinity;
      if (nearBottom && observedAt < userScrolledUpAt) return;
      atBottom = nearBottom;
      showScrollToBottom.value = !nearBottom;
      if (nearBottom) {
        // Manual return resumes follow even when touchend was lost or delayed.
        // But only a return the current touch made ends it (observed after it
        // began, by a touch that has moved the list, even if back to where it
        // found it), else growth would move the list under the finger. Either
        // way, lifting the finger at the bottom then resumes follow.
        if (
          touchScrolling &&
          observedAt >= touchStartedAt &&
          (touchMoved || container.scrollTop !== touchStartScrollTop)
        ) {
          touchScrolling = false;
        }
        userScrolled = false;
        if (savedBottomRestoration === "seeking") savedBottomRestoration = "following";
        clearPendingRestorationScroll();
        suppressExplicitSelectionClamp = false;
        stopBottomPin();
        if (!loadingFlag && followExplicitSelectionToBottom) {
          saveScroll(container.scrollTop);
        }
      } else if (!bottomPinActive && !touchScrolling) {
        // Growth can move the sentinel while follow is paused. Only handleScroll
        // may disarm an active touch; neither infer scroll-up nor re-pin here.
        if (savedBottomRestoration !== null && !pendingBareRestorationScroll) {
          // A saved semantic bottom survives startup/lazy layout that moves the
          // sentinel without confirmed navigation.
          scrollToBottom();
        } else if (!userScrolled && followExplicitSelectionToBottom) {
          // An explicitly selected conversation may grow after its first
          // bottom paint as lazy renderers hydrate. Keep the selection at its
          // promised destination unless the user has tried to scroll away.
          scrollToBottom();
        } else if (!userScrolled && performance.now() - lastScrollEventAt > 200) {
          // The sentinel left the near-bottom zone with NO scroll event: the
          // viewport didn't move, the list grew under it (a tail-first sweep
          // mount laying out near the viewport, an image decode). We were
          // following, so keep following. A real gesture always produces
          // scroll events, so it can't be misread here; layout clamps DO
          // fire scroll events, but they land at/near the bottom where the
          // sentinel stays visible and this branch isn't reached.
          scrollToBottom();
        } else {
          // The sentinel left the near-bottom zone, so we are no longer
          // following the conversation. handleScroll cannot always have
          // noticed: its event can race this async observer while
          // sentinelAtBottom is still stale-true.
          userScrolled = true;
          if (pendingBareRestorationScroll && restorationConfirmationFrame === null) {
            restorationConfirmationFrame = requestAnimationFrame(() => {
              restorationConfirmationFrame = null;
              if (pendingBareRestorationScroll && !sentinelAtBottom) {
                stopSavedBottomRestoration();
                // A slow frame lets handleScroll's debounced save run first,
                // still writing "bottom"; nothing else rewrites it until the
                // next scroll, so persist the confirmed position now.
                if (!loadingFlag) saveScroll(container.scrollTop);
              }
            });
          }
        }
      }
    },
    { root: container, rootMargin: `0px 0px ${BOTTOM_SENTINEL_MARGIN_PX}px 0px`, threshold: 0 },
  );
  ro = new ResizeObserver((entries) => {
    perfCount("chat.listResizeObserver");
    // contentRect.height is already computed for the ResizeObserver callback,
    // so reading it forces no extra layout — unlike container.scrollHeight,
    // which would lay out off-screen content-visibility chunks and stall the
    // main thread. A list shrink means the imminent scroll event is a clamp,
    // not a gesture, so record how much handleScroll should discount.
    let listHeight = lastListHeight;
    let containerHeight = lastContainerHeight;
    for (const entry of entries) {
      if (entry.target === container) containerHeight = entry.contentRect.height;
      else listHeight = entry.contentRect.height;
    }
    if (listHeight < lastListHeight) {
      // A list shrink means the imminent — or just-landed — scroll event is a
      // clamp, not a gesture. Same two orderings as container growth below,
      // handled the same way: when this shrink report arrives before the
      // clamp's scroll event, budget the pixels for handleScroll to discount;
      // when the clamp's scroll event landed first and handleScroll already
      // misread it as a scroll-up, retroactively undo the misread.
      //
      // The scroll-event-first ordering is not exotic — it is how WebKit
      // resolves content-visibility estimate deflation, and it is what made
      // Safari silently stop following streaming conversations while Chrome
      // kept scrolling. While following, the follow branch below writes a
      // scrollTop computed from list heights that include off-screen
      // .messages-chunk boxes at their contain-intrinsic-size ESTIMATES.
      // WebKit's estimates drift far from real heights (measured: a 150136px
      // target clamped to 146906 — a 3230px jump), so resolving the write
      // lays the chunks out, deflates the estimates, clamps scrollTop to the
      // real bottom, and fires the scroll event — all before this observer
      // runs. handleScroll saw an upward jump far past the unambiguous-
      // gesture threshold with clampBudget still 0 and disarmed auto-follow;
      // the viewport sat exactly at the real bottom, so the sentinel never
      // left view and the IntersectionObserver never corrected it.
      //
      // The undo's guards: the sentinel must still be at the bottom (a clamp
      // that big necessarily leaves us there; a genuine scroll-up of that
      // size does not), no real wheel/touch gesture nearby, and the misread
      // delta must be explained by this shrink.
      const listShrink = lastListHeight - listHeight;
      const now = performance.now();
      if (
        sentinelAtBottom &&
        now - inferredScrollUpAt < CLAMP_MISREAD_UNDO_WINDOW_MS &&
        now - lastScrollGestureAt > CLAMP_MISREAD_UNDO_WINDOW_MS &&
        inferredScrollUpDelta <= listShrink + 1
      ) {
        userScrolled = false;
        atBottom = true;
        showScrollToBottom.value = false;
        inferredScrollUpAt = -Infinity;
        inferredScrollUpDelta = 0;
        clearPendingRestorationScroll();
      } else {
        clampBudget += listShrink;
      }
    }
    // Container growth clamps scrollTop down too (the viewport got taller, so
    // the max offset got smaller). When we were following the bottom, that
    // clamp is not a gesture. Its scroll event may land before or after this
    // callback depending on when layout flushed, so cover both orders:
    // budget the pixels for a scroll event still to come, or retroactively
    // undo a scroll-up handleScroll already misread.
    const containerGrowth = containerHeight - lastContainerHeight;
    if (lastContainerHeight > 0 && containerGrowth > 0 && sentinelAtBottom) {
      const now = performance.now();
      if (
        now - inferredScrollUpAt < CLAMP_MISREAD_UNDO_WINDOW_MS &&
        now - lastScrollGestureAt > CLAMP_MISREAD_UNDO_WINDOW_MS &&
        inferredScrollUpDelta <= containerGrowth + 1
      ) {
        userScrolled = false;
        atBottom = true;
        showScrollToBottom.value = false;
        inferredScrollUpAt = -Infinity;
        inferredScrollUpDelta = 0;
        clearPendingRestorationScroll();
      } else {
        clampBudget += containerGrowth;
      }
    }
    lastContainerHeight = containerHeight;
    lastListHeight = listHeight;
    // Keep following pinned to the bottom as content streams in. User scroll-up
    // detection lives solely in handleScroll (with clamp discounting); inferring
    // it from resize events is what misfired on layout clamps.
    // List growth must not move the viewport before the touch can disarm follow.
    if (!userScrolled && !catchingUp && !touchScrolling) {
      // Avoid reading scrollTop after this write. In WebKit that read resolves
      // the clamped offset by synchronously laying out content-visibility
      // chunks. The observer already gives us both dimensions for free, and
      // container padding cancels out of scrollHeight - clientHeight.
      const bottomScrollTop = observedBottomScrollTop(listHeight, containerHeight);
      container.scrollTop = bottomScrollTop;
      if (listHeight > 0 && containerHeight > 0) lastObservedScrollTop = bottomScrollTop;
    } else {
      lastObservedScrollTop = container.scrollTop;
    }
  });
  // (Re)attach the element observers whenever the conversation or nodes change.
  // Loading can recreate the list, but promoting /new to a draft reuses it.
  // Re-observe even then: the reset bottom-restoration state needs a fresh
  // intersection report when the sentinel has stayed in view throughout.
  watch(
    [() => props.conversationId, messagesListRef, bottomSentinelRef],
    ([, list, sentinel]) => {
      ro?.disconnect();
      bottomObserver?.disconnect();
      // Observe the container alongside the list: container resizes (composer
      // growing/shrinking, panels opening) clamp scrollTop just like list
      // shrinks do, and must not read as user scroll-ups.
      lastContainerHeight = 0;
      ro?.observe(container);
      if (list) ro?.observe(list);
      if (sentinel) bottomObserver?.observe(sentinel);
    },
    { immediate: true, flush: "post" },
  );
}

// Save scroll on page hide.
function saveScrollNow() {
  const container = messagesContainerRef.value;
  if (!container || !props.conversationId) return;
  saveScroll(container.scrollTop);
}
function onVisChangeSave() {
  if (document.visibilityState === "hidden") saveScrollNow();
}

// Catch-up suppression on resume.
function handleVisibilityChange() {
  if (document.visibilityState === "hidden") {
    hiddenAt = Date.now();
    return;
  }
  const hiddenFor = hiddenAt ? Date.now() - hiddenAt : 0;
  hiddenAt = null;
  if (hiddenFor > 5000) catchingUp = true;
}

// Cmd/Ctrl+ArrowDown scrolls to bottom.
//
// The composer is only exempt while the caret has somewhere left to go, so the
// native "move down/to end" gesture still works mid-edit. A blanket exemption
// for every text field broke the shortcut in the most common case there is:
// selecting a conversation (or finishing a send) auto-focuses the composer, so
// the shortcut silently did nothing for a reader who had scrolled up and never
// clicked back into the message list. An empty or already-at-end composer has
// no caret movement to preserve, so scrolling is unambiguous there.
function targetOwnsArrowDown(target: HTMLElement): boolean {
  // The terminal dock. xterm swallows nearly every key, but ArrowDown with Meta
  // is one it deliberately passes through (macOS reserves the chord), and it
  // surfaces here with the empty .xterm-helper-textarea as the target -- so
  // neither the textarea rule below nor the cover check would catch it, and
  // Cmd+Down at a shell prompt scrolled the conversation behind the dock. The
  // panel sits below the message list rather than over it, so hit-testing
  // cannot see it either.
  if (target.closest(".terminal-panel")) return true;
  if (target.isContentEditable) return true;
  // tagName rather than instanceof: matches the check this replaced, and keeps
  // working for elements from another document (portals, print views).
  switch (target.tagName) {
    case "TEXTAREA": {
      const el = target as HTMLTextAreaElement;
      // A collapsed caret at the very end of the draft has nowhere further to
      // go. Anything else — text below the caret, or a live selection the key
      // would collapse — is an edit gesture worth preserving.
      return el.selectionStart !== el.selectionEnd || el.selectionEnd < el.value.length;
    }
    // Arrow keys drive most native controls: list navigation in the drawer's
    // search/rename/tag inputs, value stepping in number/date/range, selection
    // in radio groups, and opening a select. Rather than enumerate the few
    // types where ArrowDown is inert (checkbox, buttons), leave them all alone
    // -- none of them is the composer, which is the case this shortcut is for.
    case "INPUT":
    case "SELECT":
      return true;
  }
  return false;
}

// Plain PageUp/PageDown belong to the visible reading surface. The composer is
// deliberately exempt even though it owns focus; modified page keys and other
// editable or independently scrollable controls keep their native behavior.
function targetOwnsPageKey(target: HTMLElement, container: HTMLElement): boolean {
  if (target.closest(".terminal-panel")) return true;
  if (target.classList.contains("message-textarea")) return false;
  if (target.isContentEditable) return true;
  if (target.tagName === "INPUT" || target.tagName === "TEXTAREA" || target.tagName === "SELECT") {
    return true;
  }

  for (let el: HTMLElement | null = target; el && el !== chatRootRef.value; el = el.parentElement) {
    if (el === container) return false;
    const overflowY = getComputedStyle(el).overflowY;
    if (
      (overflowY === "auto" || overflowY === "scroll" || overflowY === "overlay") &&
      el.scrollHeight > el.clientHeight + 1
    ) {
      return true;
    }
  }
  return false;
}

// True when something is drawn over the message list: the diff viewer, git
// graph, command palette, a modal dialog. Scrolling a list the user cannot see
// is never what they meant, and those overlays have their own keyboard
// bindings. Hit-testing covers every overlay without this component having to
// know about any of them, and can't be fooled by one that renders into a
// portal outside our subtree.
//
// Three probes down the middle rather than one: an overlay covers all of them,
// while a tooltip or floating toolbar parked over a single point does not. The
// points are clamped into the viewport because elementFromPoint returns null
// for anything outside it, which would otherwise read as "covered" whenever
// the container extends past the window. Costs one layout read per keypress,
// which is not a hot path.
function messageListCovered(container: HTMLElement): boolean {
  const rect = container.getBoundingClientRect();
  const left = Math.max(rect.left, 0);
  const right = Math.min(rect.right, window.innerWidth);
  const top = Math.max(rect.top, 0);
  const bottom = Math.min(rect.bottom, window.innerHeight);
  // Entirely offscreen or zero-sized: nothing to scroll into view.
  if (right <= left || bottom <= top) return true;
  const x = (left + right) / 2;
  return [0.25, 0.5, 0.75].every((f) => {
    const hit = document.elementFromPoint(x, top + (bottom - top) * f);
    return !hit || !container.contains(hit);
  });
}

function handleScrollKeyDown(e: KeyboardEvent) {
  if (isImeComposing(e)) return;
  if (e.key === "PageUp" || e.key === "PageDown") {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || e.defaultPrevented) return;
    const container = messagesContainerRef.value;
    if (!container) return;
    const target = e.target as HTMLElement | null;
    const root = chatRootRef.value;
    const direction: -1 | 1 = e.key === "PageUp" ? -1 : 1;
    if (
      target &&
      target !== document.body &&
      (!root?.contains(target) || targetOwnsPageKey(target, container))
    ) {
      return;
    }
    if (messageListCovered(container)) return;

    e.preventDefault();
    const pageDistance = Math.round(container.clientHeight * 0.85);
    if (direction > 0 && lastListHeight > 0 && lastContainerHeight > 0) {
      const bottomScrollTop = observedBottomScrollTop(lastListHeight, lastContainerHeight);
      if (container.scrollTop + pageDistance >= bottomScrollTop) {
        scrollToBottom();
        return;
      }
    }
    if (direction < 0 && container.scrollTop > 0) {
      lastScrollGestureAt = performance.now();
      markUserScrolledUp();
    }
    container.scrollBy({ top: direction * pageDistance });
    return;
  }

  if (e.key === "Home" || e.key === "ArrowUp") {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || e.defaultPrevented) return;
    const container = messagesContainerRef.value;
    const target = e.target as HTMLElement | null;
    const root = chatRootRef.value;
    if (!container || !target || target === document.body) return;
    if (!root?.contains(target) || messageListCovered(container)) return;
    if (
      target.closest(".terminal-panel") ||
      target.isContentEditable ||
      target.tagName === "INPUT" ||
      target.tagName === "TEXTAREA" ||
      target.tagName === "SELECT"
    ) {
      return;
    }
    lastScrollGestureAt = performance.now();
    markUserScrolledUp();
    return;
  }

  if (e.key !== "ArrowDown") return;
  const mod = e.metaKey || e.ctrlKey;
  if (!mod || e.altKey || e.shiftKey) return;
  // Something closer to the key already claimed it -- notably the composer's
  // slash-command and /model autocomplete menus, which step their selection
  // with ArrowDown regardless of modifiers. Those handlers sit on the element
  // itself, so they have run by the time this document-level listener does.
  if (e.defaultPrevented) return;
  const target = e.target as HTMLElement | null;
  if (target && targetOwnsArrowDown(target)) return;
  const container = messagesContainerRef.value;
  if (!container || messageListCovered(container)) return;
  e.preventDefault();
  scrollToBottomForUser();
}

// ?diff=<hash> on mount opens the diff viewer for that commit.
onMounted(() => {
  const params = new URLSearchParams(window.location.search);
  const commit = params.get("diff");
  if (commit) {
    const cwdParam = params.get("cwd") || undefined;
    const machine = params.get("expected_machine") ?? undefined;
    const file = params.get("file") ?? undefined;
    const root = params.get("expected_checkout");
    const open = () => handleOpenDiffViewer(commit, cwdParam, machine, file, root);
    if (window.location.pathname.startsWith("/c/") && !props.currentConversation) {
      watch(() => props.currentConversation, open, { once: true });
    } else {
      open();
    }
    params.delete("expected_checkout");
    params.delete("expected_machine");
    params.delete("diff");
    params.delete("cwd");
    params.delete("file");
    const qs = params.toString();
    window.history.replaceState(
      {},
      "",
      `${window.location.pathname}${qs ? `?${qs}` : ""}${window.location.hash}`,
    );
  }

  setupScrollObservers();
  document.addEventListener("visibilitychange", onVisChangeSave);
  window.addEventListener("beforeunload", saveScrollNow);
  document.addEventListener("visibilitychange", handleVisibilityChange);
  document.addEventListener("keydown", handleScrollKeyDown);
  document.addEventListener("keydown", handleTerminalShortcut, true);
  document.addEventListener("keydown", handleMenuShortcut);
});

onUnmounted(() => {
  teardownSubscriptions();
  stopBottomPin();
  tailSweepToken++; // cancel any in-flight background mount sweep
  cancelPendingIdle();
  const container = messagesContainerRef.value;
  container?.removeEventListener("scroll", handleScroll);
  container?.removeEventListener("wheel", handleBottomPinWheel);
  container?.removeEventListener("touchstart", handleBottomPinTouch);
  container?.removeEventListener("touchend", handleScrollTouchEnd);
  container?.removeEventListener("touchcancel", handleScrollTouchCancel);
  container?.removeEventListener("pointerdown", handleScrollPointerDown);
  window.removeEventListener("pointerup", handleScrollPointerUp);
  window.removeEventListener("pointercancel", handleScrollPointerCancel);
  if (scrollSaveTimer) clearTimeout(scrollSaveTimer);
  clearPendingRestorationScroll();
  ro?.disconnect();
  bottomObserver?.disconnect();
  topObserver?.disconnect();
  document.removeEventListener("visibilitychange", onVisChangeSave);
  window.removeEventListener("beforeunload", saveScrollNow);
  document.removeEventListener("visibilitychange", handleVisibilityChange);
  document.removeEventListener("keydown", handleScrollKeyDown);
  document.removeEventListener("keydown", handleTerminalShortcut, true);
  document.removeEventListener("keydown", handleMenuShortcut);
  mobileMq.removeEventListener("change", onMobileChange);
  if (loadingProgressDelay) clearTimeout(loadingProgressDelay);
  if (highlightTimeout) clearTimeout(highlightTimeout);
  // Module state: a view left open would reappear over the next conversation.
  closeImageComment();
  closeMarkdownDoc();
});
</script>

<style scoped>
.chat-diff-nav {
  display: flex;
  flex: none;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-bottom: 1px solid var(--border-color);
  font-size: 13px;
}
.chat-diff-nav select, .chat-diff-nav button {
  color: var(--text-primary);
  background: var(--bg-secondary);
  border: 0;
  border-radius: 6px;
  cursor: pointer;
  min-height: 32px;
  padding: 0 8px;
  white-space: nowrap;
}
.chat-diff-nav select { min-width: 0; flex: 1; text-overflow: ellipsis; }
.chat-diff-nav button:disabled { opacity: .4; }
.chat-diff-nav .chat-diff-back { flex: none; margin-right: auto; background: none; color: var(--blue-text, #2560a6); font-size: 15px; font-weight: 600; min-height: 40px; padding: 0 4px; }
.rename-suggest {
  margin-right: auto;
}
</style>
