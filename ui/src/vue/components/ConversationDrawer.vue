<!-- Vue port of components/ConversationDrawer.tsx. The conversation
     list/search/group/archive/rename/tags/delete/drafts sidebar. PRESERVES
     EXACTLY the e2e + i18n contract: classes .drawer/.drawer.open,
     .conversation-item/.active, .conversation-title, .conversation-group,
     .conversation-group-label; aria-labels come from i18n t() keys
     ("Open conversations", "View options", closeConversations,
     collapseSidebar, searchConversations, clearSearch, newConversation, plus
     archive/restore/delete_/rename/editTags/removeTag/cancel). Reuses
     utils/conversationSort, utils/tildify, vue/utils/openInNewTab.

     NOTE: the App-level `.backdrop` element lives in App.tsx / the parent
     (ChatInterface), not here — mirroring the React component which renders
     only the drawer.

     Public API (consumed by ChatInterface):
       Props:
         isOpen: boolean
         isCollapsed: boolean
         conversations: ConversationWithState[]
         currentConversationId: string | null
         viewedConversation?: Conversation | null
         showActiveTrigger?: number   // increment to switch back to active view
         messageSentTrigger?: number  // increment after sending in the current chat
       Emits:
         (e: "close"): void                         // onClose
         (e: "toggle-collapse"): void               // onToggleCollapse
         (e: "select-conversation", c: Conversation): void   // onSelectConversation
         (e: "new-conversation"): void              // onNewConversation
         (e: "removed", id: string, next?: Conversation | null): void  // archived or deleted
         (e: "unarchived", c: Conversation): void   // onConversationUnarchived
         (e: "renamed", c: Conversation): void      // onConversationRenamed -->
<template>
  <div
    :class="`drawer ${isOpen ? 'open' : ''} ${isCollapsed ? 'collapsed' : ''} row-size-${rowSize}${selectionMode ? ' selection-mode' : ''}`"
    @keydown.esc="cancelSelection"
  >
    <!-- Header -->
    <div class="drawer-header">
      <h2 v-if="showArchived" class="app-bar-title drawer-title">
        {{ t("archived") }}
      </h2>
      <div class="drawer-header-actions">
        <!-- Search toggle button -->
        <Button
          :class="`btn-icon${searchToolbarActive ? ' search-toggle-active' : ''}`"
          text
          severity="secondary"
          :aria-label="t('searchConversations')"
          v-tooltip.top="searchTooltip"
          @click="toggleSearch"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z"
            />
          </svg>
        </Button>
        <!-- View menu: grouping and row size. -->
        <div ref="groupMenuRef" class="group-by-wrapper">
          <Button
            :class="`btn-icon${groupBy !== 'none' ? ' group-by-active' : ''}`"
            text
            severity="secondary"
            :aria-label="t('viewOptions')"
            v-tooltip.top="t('viewOptions')"
            :aria-expanded="groupMenuOpen"
            @click="groupMenuOpen = !groupMenuOpen"
          >
            <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                :stroke-width="2"
                d="M12 6V4m0 2a2 2 0 100 4m0-4a2 2 0 110 4m-6 8a2 2 0 100-4m0 4a2 2 0 110-4m0 4v2m0-6V4m6 6v10m6-2a2 2 0 100-4m0 4a2 2 0 110-4m0 4v2m0-6V4"
              />
            </svg>
          </Button>
          <div v-if="groupMenuOpen" class="group-by-menu">
            <template v-if="!showArchived">
              <div class="group-by-menu-heading">{{ t("groupBy") }}</div>
              <button
                v-for="value in groupByOptions"
                :key="value"
                :class="`group-by-menu-item${groupBy === value ? ' active' : ''}`"
                @click="
                  handleGroupByChange(value);
                  groupMenuOpen = false;
                "
              >
                {{ groupByLabel(value) }}
              </button>
              <div class="group-by-menu-separator" />
            </template>
            <div id="drawer-row-size-heading" class="group-by-menu-heading">
              {{ t("rowSize") }}
            </div>
            <!-- Stays open on a choice, to compare sizes. -->
            <div role="group" aria-labelledby="drawer-row-size-heading">
              <button
                v-for="size in ROW_SIZES"
                :key="size"
                type="button"
                :class="`group-by-menu-item${rowSize === size ? ' active' : ''}`"
                :aria-pressed="rowSize === size"
                :data-testid="`row-size-${size}`"
                @click="rowSize = size"
              >
                {{ rowSizeLabel(size) }}
              </button>
            </div>
            <template v-if="!showArchived">
              <div class="group-by-menu-separator" />
              <button
                class="group-by-menu-item"
                @click="
                  resortKey += 1;
                  groupMenuOpen = false;
                "
              >
                <svg
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                  class="group-by-menu-icon"
                  aria-hidden="true"
                >
                  <path
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    :stroke-width="2"
                    d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
                  />
                </svg>
                {{ t("resortNow") }}
              </button>
            </template>
          </div>
        </div>
        <Button
          v-if="groupBy === 'project'"
          class="btn-icon"
          text
          severity="secondary"
          :aria-label="t('newProject')"
          v-tooltip.top="t('newProject')"
          @click="workspace.startNewProject()"
        >
          <i class="pi pi-folder-plus" aria-hidden="true" />
        </Button>
        <!-- New conversation button -->
        <Button
          v-if="!showArchived"
          class="btn-icon"
          text
          severity="secondary"
          :aria-label="t('newConversation')"
          v-tooltip.top="t('newConversation')"
          @click="onNewConversationClick"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M12 4v16m8-8H4"
            />
          </svg>
        </Button>
        <Button
          class="btn-icon hide-on-desktop"
          text
          severity="secondary"
          :aria-label="t('closeConversations')"
          @click="emit('close')"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M6 18L18 6M6 6l12 12"
            />
          </svg>
        </Button>
        <!-- Collapse button - desktop only -->
        <Button
          class="btn-icon show-on-desktop-only"
          text
          severity="secondary"
          :aria-label="t('collapseSidebar')"
          v-tooltip.top="t('collapseSidebar')"
          @click="emit('toggle-collapse')"
        >
          <svg fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M11 19l-7-7 7-7m8 14l-7-7 7-7"
            />
          </svg>
        </Button>
      </div>
    </div>

    <ServerReachability :restarting="restarting" />
    <p v-if="rowError" class="error-line drawer-error drawer-row-error" role="alert">
      {{ rowError }}
      <button type="button" class="text-button" @click="rowError = ''">{{ t("dismiss") }}</button>
    </p>
    <p
      v-if="customizations.requestError.value"
      class="error-line drawer-error"
      role="alert"
    >
      {{ customizations.requestError.value.message }}
      <button type="button" class="text-button" @click="customizations.requestError.value = null">
        Dismiss
      </button>
    </p>

    <div
      v-if="groupBy === 'daily'"
      class="drawer-day-filter"
      data-testid="conversation-day-filter"
      role="group"
      aria-label="Daily, by last-touched date"
    >
      <button type="button" class="drawer-day-arrow" aria-label="Previous day" @click="pageDay(-1)">
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M15 18l-6-6 6-6"
          />
        </svg>
      </button>
      <button
        type="button"
        class="drawer-day-label"
        title="Choose a day"
        :aria-label="`Choose day: ${selectedDayLabel}, ${displayedConversations.length} chats`"
        aria-haspopup="dialog"
        :aria-expanded="dayCalendarOpen"
        aria-live="polite"
        @click="dayCalendarRef?.toggle($event)"
      >
        <span class="drawer-day-date">{{ selectedDayLabel }}</span>
        <span class="drawer-day-count">{{ displayedConversations.length }}</span>
      </button>
      <button
        type="button"
        class="drawer-day-arrow"
        aria-label="Next day"
        :disabled="!canPageForward"
        @click="pageDay(1)"
      >
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 18l6-6-6-6" />
        </svg>
      </button>
      <button
        v-if="!selectedDayIsToday"
        type="button"
        class="drawer-day-today"
        @click="selectDay(shiftLocalDay(new Date(), 0))"
      >
        Today
      </button>
      <button
        type="button"
        class="drawer-day-close"
        aria-label="Turn off Daily"
        v-tooltip.top="'Turn off Daily'"
        @click="handleGroupByChange('none')"
      >
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M6 18L18 6M6 6l12 12"
          />
        </svg>
      </button>
    </div>
    <Popover
      ref="dayCalendarRef"
      :pt="{ root: { class: 'drawer-day-calendar', 'aria-label': 'Choose last-touched day' } }"
      @show="dayCalendarOpen = true"
      @hide="dayCalendarOpen = false"
    >
      <DatePicker
        :model-value="selectedDay"
        :max-date="shiftLocalDay(new Date(), 0)"
        inline
        @date-select="selectDay($event)"
      >
        <template #date="{ date }">
          <span
            class="drawer-calendar-date"
            :title="`${calendarDayCount(date)} chats last touched`"
          >
            <span class="drawer-calendar-day-number">{{ date.day }}</span>
            <span class="drawer-calendar-activity">
              <span v-if="calendarDayCount(date) > 0" class="drawer-calendar-count">
                {{ calendarDayCount(date) }}
              </span>
            </span>
          </span>
        </template>
        <template #footer>
          <Button
            class="drawer-calendar-today"
            label="Today"
            text
            size="small"
            @click="selectDay(shiftLocalDay(new Date(), 0))"
          />
        </template>
      </DatePicker>
    </Popover>

    <!-- Search/filter shell. Text and committed filter pills share one
         wrapping editor; the filter actions stay directly underneath it. -->
    <div v-if="searchOpen" ref="searchWrapRef" class="drawer-search">
      <div class="drawer-search-shell">
        <div class="drawer-search-row">
          <svg
            class="drawer-search-icon"
            fill="none"
            stroke="currentColor"
            viewBox="0 0 24 24"
            width="16"
            height="16"
          >
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              :stroke-width="2"
              d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z"
            />
          </svg>
          <div class="drawer-query-with-activity">
            <span v-if="activityFilter" class="conversation-query-editor drawer-activity-token">
              <span class="conversation-query-token" data-conversation-query-token="activity">
                <span class="conversation-query-token-prefix">{{ activityFilter.mode }}:</span>
                <span class="conversation-query-token-value">{{ activityFilter.label }}</span>
                <button
                  type="button"
                  class="conversation-query-token-delete"
                  aria-label="Remove activity filter"
                  @click="setActivity(null)"
                />
              </span>
            </span>
            <ConversationQueryEditor
              ref="queryEditorRef"
              v-model="searchQuery"
              :placeholder="t('searchOrTagPlaceholder')"
              :ariaLabelText="t('searchConversations')"
              @keydown="onSearchKeyDown"
              @structured-edit-change="activeStructuredEdit = $event"
            />
          </div>
          <button
            v-if="searchQuery.trim()"
            type="button"
            class="drawer-search-clear"
            :aria-label="t('clearSearch')"
            v-tooltip.top="t('clearSearch')"
            @click="clearSearch"
          >
            ✕
          </button>
        </div>
      </div>
      <ConversationBulkActions
        v-if="selectionMode"
        :selected="selectedConversations"
        :all="selectableConversations"
        :projects="workspace.data.value?.projects ?? []"
        :all-selected="allSelected"
        :archived-only="showArchived"
        :can-move="canMoveSelection"
        :busy="bulkBusy"
        :apply-tags="applyBulkTags"
        :move="moveSelection"
        @toggle-all="toggleSelectAll"
        @cancel="cancelSelection"
        @archive="archiveSelection"
      />
      <div v-else class="drawer-filter-actions">
        <button
          type="button"
          class="drawer-filter-action drawer-activity-trigger"
          :class="{ 'drawer-filter-action-on': parsedQuery.unreadOnly }"
          data-testid="activity-filter"
          @click="activityPopover?.toggle($event)"
        >
          Activity <i class="pi pi-angle-down" aria-hidden="true" />
        </button>
        <span
          v-if="multipleParticipantsAvailable"
          class="drawer-filter-action-wrap"
          v-tooltip.top="addUserFilterTooltip"
        >
          <button
            type="button"
            class="drawer-filter-action"
            aria-label="Add user filter"
            :disabled="currentOfferedUsers.length === 0"
            @click="startUserFilter"
          >
            @ user
          </button>
        </span>
        <button
          type="button"
          class="drawer-filter-action"
          aria-label="Add tag filter"
          @click="startTagFilter"
        >
          # tag
        </button>

        <button
          v-if="isSearching"
          type="button"
          class="drawer-filter-action drawer-search-shelley"
          :disabled="enhanceDisabled"
          title="Open a search conversation with AI. Provider billing applies."
          @click="openEnhancement"
        >
          Ask Shelley
        </button>
        <span
          class="drawer-filter-result-count"
          :aria-label="`${displayedConversations.length} results`"
        >
          {{ displayedConversations.length }}
        </span>
        <Button
          class="btn-icon"
          icon="pi pi-list-check"
          text
          severity="secondary"
          aria-label="Select conversations"
          v-tooltip.top="'Select conversations'"
          @click="startSelection"
        />
      </div>
      <Popover ref="activityPopover" :pt="{ root: { class: 'drawer-bulk-popover' } }">
        <label class="drawer-activity-unread">
          <input
            type="checkbox"
            data-testid="unread-toggle"
            :checked="parsedQuery.unreadOnly"
            @change="toggleUnreadFilter"
          />
          Unread or working
        </label>
        <button type="button" class="tag-filter-option" @click="setActivity(null)">Any</button>
        <template v-for="mode in ['active', 'inactive'] as const" :key="mode">
          <div class="text-secondary drawer-activity-heading">
            {{ mode === "active" ? "Active" : "Inactive" }}
          </div>
          <button
            v-for="period in activityPeriods"
            :key="period.days"
            type="button"
            class="tag-filter-option"
            @click="
              setActivity({
                mode,
                days: period.days,
                label: mode === 'active' ? `<${period.short}` : `${period.short}+`,
              })
            "
          >
            {{ mode === "active" ? period.recent : `${period.short}+` }}
          </button>
        </template>
      </Popover>
      <div v-if="bulkStatus" class="drawer-bulk-status" role="status">
        <span>{{ bulkStatus }}</span>
        <Button
          v-if="bulkUndo"
          label="Undo"
          text
          size="small"
          severity="secondary"
          :disabled="bulkBusy"
          @click="undoBulk"
        />
      </div>
      <p v-if="enhanceError" role="alert">{{ enhanceError }}</p>
      <p v-if="searchOpen && chapterError && !searchError" role="alert">{{ chapterError }}</p>
      <!-- Tag dropdown. Opens on a `tag:` term, listing only tags carried by
           conversations still on screen, each with the count it would leave —
           so a suggestion can never lead to an empty list. -->
      <div
        v-if="tagMenuOpen"
        class="tag-filter-menu"
        data-testid="tag-filter-panel"
        role="listbox"
        @mousedown.prevent
      >
        <div v-if="visibleOfferedTags.length > 0" class="tag-filter-options scrollable">
          <button
            v-for="(offer, i) in visibleOfferedTags"
            :key="offer.tag"
            type="button"
            role="option"
            :aria-selected="i === highlightIndex"
            :class="`tag-filter-option${i === highlightIndex ? ' highlighted' : ''}`"
            :data-testid="offer.untagged ? 'tag-filter-untagged-option' : 'tag-filter-option'"
            :data-tag="offer.tag"
            @mousemove="highlightIndex = i"
            @click="chooseTerm(offer.term)"
          >
            <span
              :class="`tag-filter-option-name${offer.untagged ? ' tag-filter-option-untagged' : ''}`"
            >
              <span v-if="!offer.untagged" class="conversation-tag-hash">#</span>{{ offer.tag }}
            </span>
            <span class="tag-filter-option-count">{{ offer.count }}</span>
          </button>
        </div>
        <div v-else class="tag-filter-menu-empty">
          {{ activeTagPrefix ? t("noMatchingTags") : t("noTagsToNarrow") }}
        </div>
      </div>
      <div
        v-else-if="userMenuOpen"
        class="tag-filter-menu"
        data-testid="user-filter-panel"
        role="listbox"
        @mousedown.prevent
      >
        <div v-if="visibleOfferedUsers.length > 0" class="tag-filter-options scrollable">
          <button
            v-for="(offer, i) in visibleOfferedUsers"
            :key="offer.email"
            type="button"
            role="option"
            :aria-selected="i === highlightIndex"
            :class="`tag-filter-option${i === highlightIndex ? ' highlighted' : ''}`"
            data-testid="user-filter-option"
            @mousemove="highlightIndex = i"
            @click="chooseUser(offer.term)"
          >
            <span class="tag-filter-option-name">{{ offer.email }}</span>
            <span class="tag-filter-option-count">{{ offer.count }}</span>
          </button>
        </div>
        <div v-else class="tag-filter-menu-empty">
          {{ activeUserPrefix?.trim() ? "No matching users" : "No more users to add" }}
        </div>
      </div>
    </div>

    <div v-if="showPriorityTools && !selectionMode" class="priority-tools">
      <div class="nav-tabs" role="group" aria-label="Sort conversations">
        <button
          v-for="mode in (['priority', 'none'] as const)"
          :key="mode"
          type="button"
          class="nav-tab"
          :class="{ active: groupBy === mode }"
          :aria-pressed="groupBy === mode"
          :title="groupBy === mode ? t('resortNow') : undefined"
          @click="changeSort(mode)"
        >
          {{ mode === "priority" ? "Priority" : "Recent" }}
          <i
            v-if="groupBy === mode && ((parsedQuery.unreadOnly && inbox.held) || (mode === 'priority' && priorityChanged))"
            class="pi pi-refresh"
            aria-hidden="true"
          />
        </button>
      </div>
      <div v-if="groupBy === 'priority' || requests.length || requestsOnly || bulkDismissal" class="priority-actions">
        <button
          type="button"
          class="nav-tab request-filter"
          :aria-pressed="requestsOnly"
          @click="toggleRequests"
        >
          <ActivityMark mark="input" aria-hidden="true" />
          Needs me {{ requests.length }}
        </button>
        <button
          v-if="bulkDismissal"
          type="button"
          class="nav-tab undo-request"
          :disabled="bulkDismissal.saving"
          title="Restore dismissed requests"
          @click="bulkDismissal.undo"
        >
          Undo
        </button>
        <button
          v-else-if="requests.length"
          type="button"
          class="nav-tab"
          title="Dismiss requests without marking chats read"
          @click="dismissInput(requests)"
        >
          Dismiss all
        </button>
      </div>
    </div>

    <!-- Conversations list -->
    <div ref="drawerBody" class="drawer-body scrollable">
      <div
        v-if="isSearching && searching && searchResults === null"
        class="text-secondary drawer-empty-state"
      >
        <p>{{ t("searching") }}</p>
      </div>
      <div v-else-if="isSearching && searchError" role="alert" class="drawer-empty-state">
        <p>{{ searchError }}</p>
        <Button text :label="t('retry')" @click="refreshSearchResults" />
      </div>
      <div
        v-else-if="loadingArchived && showArchived && !isSearching"
        class="text-secondary drawer-empty-state"
      >
        <p>{{ t("loading") }}</p>
      </div>
      <div
        v-else-if="showPriorityTools && requestsOnly && !topLevelConversations.length"
        class="text-secondary drawer-empty-state"
      >
        No chats need you right now.
      </div>
      <div
        v-else-if="emptiedByTagFilter"
        class="text-secondary drawer-empty-state"
        data-testid="tag-filter-empty"
      >
        <p>{{ t("noConversationsMatchTags") }}</p>
        <Button
          class="drawer-empty-state-action"
          severity="secondary"
          size="small"
          data-testid="tag-filter-empty-clear"
          @click="clearTagFilter"
        >
          {{ t("clearTagFilter") }}
        </Button>
      </div>
      <div
        v-else-if="emptiedByParticipantFilter"
        class="text-secondary drawer-empty-state"
        data-testid="participant-filter-empty"
      >
        <p>{{ t("noSearchResults") }}</p>
        <Button
          class="drawer-empty-state-action"
          severity="secondary"
          size="small"
          @click="clearParticipantFilter"
        >
          Show all conversations
        </Button>
      </div>
      <div
        v-else-if="parsedQuery.unreadOnly && displayedConversations.length === 0"
        class="text-secondary drawer-empty-state"
        data-testid="unread-filter-empty"
      >
        <p>No unread or working conversations</p>
        <Button
          class="drawer-empty-state-action"
          severity="secondary"
          size="small"
          @click="toggleUnreadFilter"
        >
          Clear unread filter
        </Button>
      </div>
      <div
        v-else-if="groupBy === 'project' && projectGroups"
        class="conversation-list project-list"
      >
        <section
          v-if="namingProject"
          class="conversation-group project-group"
          data-testid="new-project-row"
        >
          <div class="project-heading project-naming">
            <i class="pi pi-folder-plus" aria-hidden="true" />
            <NameField
              initial=""
              :label="t('newProject')"
              :placeholder="t('projectNamePlaceholder')"
              :check="workspace.projectNameCheck('')"
              :submit="createProject"
              @done="workspace.namingProject.value = false"
            />
          </div>
        </section>
        <section
          v-for="group in projectGroups"
          :key="group.id"
          class="conversation-group project-group"
          :aria-label="group.label"
        >
          <div
            class="project-heading"
            :class="{ active: group.project && group.project.id === shownProjectId }"
          >
            <button
              type="button"
              class="project-toggle"
              :aria-label="
                t(projectGroupCollapsed(group) ? 'unfoldProject' : 'foldProject').replace(
                  '{project}',
                  group.label,
                )
              "
              :aria-expanded="!projectGroupCollapsed(group)"
              @click="toggleProjectGroup(group)"
            >
              <i
                class="pi pi-chevron-down"
                :class="{ 'project-chevron-collapsed': projectGroupCollapsed(group) }"
                aria-hidden="true"
              />
            </button>
            <component
              :is="group.project ? 'a' : 'span'"
              class="project-select"
              :href="
                group.project ? projectViewPath({ id: group.project.id }) : undefined
              "
              :aria-current="
                group.project && group.project.id === shownProjectId ? 'page' : undefined
              "
              :title="group.label"
              @click="selectProject($event, group.project)"
            >
              <span class="conversation-group-label">{{ group.label }}</span>
              <span class="conversation-group-count">{{ group.conversations.length }}</span>
              <ActivityMark
                :mark="
                  foldedProjectMark(
                    projectGroupCollapsed(group),
                    group.conversations,
                    activity.mark,
                  )
                "
                :title="t('agentIsWorking')"
                data-testid="project-working-indicator"
              />
            </component>
            <button
              v-if="!showArchived"
              type="button"
              class="project-icon-button"
              :aria-label="t('newConversationInProject').replace('{project}', group.label)"
              :title="t('newConversationInProject').replace('{project}', group.label)"
              @click="workspace.newProjectConversation(group.project?.name)"
            >
              <i class="pi pi-plus" aria-hidden="true" />
            </button>
          </div>
          <ProjectVMSetup v-if="group.project" :vm="group.project.vm" />
          <p
            v-for="vm in vmCleanupIssues(group.project?.name)"
            :key="vm.conversation_id"
            class="error-line project-vm-cleanup"
            role="alert"
          >
            <a :href="`/c/${vm.conversation_id}`">{{ vm.vm_name }}</a
            >: {{ vm.error }}
          </p>
          <template v-if="!projectGroupCollapsed(group)">
            <template v-for="conv in group.conversations" :key="conv.conversation_id">
              <ConversationRow :conversation="conv">
                <CustomizationStatus
                  v-if="rowSize === 'short' && customizationFor(conv.conversation_id)"
                  compact
                  :state="customizationFor(conv.conversation_id)!"
                  :pending-conversation="customizations.pendingConversation.value"
                  :unavailable="customizations.unavailable.value"
                />
              </ConversationRow>
              <CustomizationStatus
                v-if="rowSize !== 'short' && customizationFor(conv.conversation_id)"
                :state="customizationFor(conv.conversation_id)!"
                :pending-conversation="customizations.pendingConversation.value"
                :unavailable="customizations.unavailable.value"
                @restart="
                  customizations.mutate(
                    customizationFor(conv.conversation_id)!,
                    'restart',
                  )
                "
                @cancel-auto-restart="
                  customizations.mutate(
                    customizationFor(conv.conversation_id)!,
                    'cancelAutoRestart',
                  )
                "
              />
            </template>
          </template>
        </section>
        <p v-if="!projectGroups.length" class="text-secondary drawer-empty-state">
          {{ showArchived ? t("noArchivedConversations") : t("noSearchResults") }}
        </p>
      </div>
      <div
        v-else-if="selectedDay && displayedConversations.length === 0"
        class="text-secondary drawer-empty-state"
        data-testid="day-filter-empty"
      >
        <p>No matching chats for {{ selectedDayLabel }}.</p>
      </div>
      <div
        v-else-if="displayedConversations.length === 0"
        class="text-secondary drawer-empty-state"
      >
        <p>
          {{
            isSearching
              ? t("noSearchResults")
              : showArchived
                ? t("noArchivedConversations")
                : t("noConversationsYet")
          }}
        </p>
        <p v-if="!showArchived && !isSearching" class="text-sm drawer-empty-state-hint">
          {{ t("startNewToGetStarted") }}
        </p>
      </div>
      <div v-else-if="groupedConversations" class="conversation-list">
        <div v-for="[key, group] in groupedConversations" :key="key" class="conversation-group">
          <button
            class="conversation-group-header"
            :aria-expanded="!collapsedGroups.has(key)"
            @click="toggleGroup(key)"
          >
            <svg
              fill="none"
              stroke="currentColor"
              viewBox="0 0 24 24"
              class="conversation-group-chevron"
              :style="{ transform: collapsedGroups.has(key) ? 'rotate(-90deg)' : 'rotate(0deg)' }"
            >
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                :stroke-width="2"
                d="M19 9l-7 7-7-7"
              />
            </svg>
            <span class="conversation-group-label" :title="groupTitle(key, group)">
              {{ group.label }}
            </span>
            <span class="conversation-group-count">{{ group.conversations.length }}</span>
          </button>
          <template v-if="!collapsedGroups.has(key)">
            <ConversationRow
              v-for="conv in group.conversations"
              :key="conv.conversation_id"
              :conversation="conv"
            />
          </template>
        </div>
      </div>
      <div
        v-else-if="cacheActiveTopLevelRows"
        class="conversation-list"
        :class="{ 'priority-list': showPriorityTools }"
      >
        <div
          v-for="conv in orderedTopLevelConversations"
          v-show="displayedConversationIds.has(conv.conversation_id)"
          :key="conv.conversation_id"
          class="conversation-row-cache"
        >
          <ConversationRow :conversation="conv" />
        </div>
      </div>
      <div v-else class="conversation-list">
        <ConversationRow
          v-for="conv in displayedConversations"
          :key="conv.conversation_id"
          :conversation="conv"
        />
      </div>
    </div>

    <!-- Footer with archived toggle -->
    <div class="drawer-footer">
      <Button
        class="drawer-footer-button"
        severity="secondary"
        @click="showArchived = !showArchived"
      >
        <svg fill="none" stroke="currentColor" viewBox="0 0 24 24" class="drawer-icon-size">
          <path
            v-if="showArchived"
            stroke-linecap="round"
            stroke-linejoin="round"
            :stroke-width="2"
            d="M11 15l-3-3m0 0l3-3m-3 3h8M3 12a9 9 0 1118 0 9 9 0 01-18 0z"
          />
          <path
            v-else
            stroke-linecap="round"
            stroke-linejoin="round"
            :stroke-width="2"
            d="M5 8h14M5 8a2 2 0 110-4h14a2 2 0 110 4M5 8v10a2 2 0 002 2h10a2 2 0 002-2V8m-9 4h4"
          />
        </svg>
        <span>{{ showArchived ? t("backToConversations") : t("viewArchived") }}</span>
      </Button>
    </div>

    <!-- PrimeVue waits for enter to finish before focusing the menu for Escape. -->
    <ContextMenu
      ref="contextMenuRef"
      :model="contextMenuItems"
      :aria-label="t('actions')"
      :pt="{ ...navMenuPt('conversation-context-menu'), transition: { css: false } }"
      @hide="onContextMenuHide"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onUnmounted, provide, ref, shallowRef, watch } from "vue";
import type {
  Conversation,
  ConversationWithParticipants,
  ConversationWithState,
} from "../../types";
import { api } from "../../services/api";
import {
  mergeChapterResults,
  scoreChapterIndex,
  type ChapterIndex,
} from "../../utils/chapterSearch";
import { useI18n } from "../composables/i18n";
import {
  sortConversationsByBucket,
  maxBucket,
  applyStableOrder,
  applyStableKeyOrder,
  neighborAfterRemoval,
} from "../../utils/conversationSort";
import { tildifyPath } from "../../utils/tildify";
import { titleSlug } from "../../utils/conversationTitle";
import { isImeComposing } from "../../utils/imeComposing";
import { filterConversationsByDay, shiftLocalDay } from "../../utils/conversationDayFilter";
import {
  compareParticipantGroupKeys,
  filterConversationsByParticipantQuery,
  hasMultiParticipantConversation,
  hasOtherParticipant,
  participantGroupKey,
  participantGroupLabel,
} from "../../utils/conversationParticipantFilter";
import {
  clearConversationQueryText,
  omitStructuredQueryEdit,
  type ActiveStructuredQueryEdit,
} from "../../utils/conversationQuery";
import ActivityMark from "./ActivityMark.vue";
import { handleModifiedNavClick } from "../utils/openInNewTab";
import { COMPOSER_ROW_ID } from "../../utils/composerRow";
import {
  loadCollapsedGroups,
  loadProjectFolds,
  saveCollapsedGroups,
  saveProjectFolds,
} from "../../utils/drawerFolds";
import ConversationRow from "./ConversationDrawerRow.vue";
import ConversationBulkActions from "./ConversationBulkActions.vue";
import ProjectVMSetup from "./ProjectVMSetup.vue";
import NameField from "./NameField.vue";
import CustomizationStatus from "./CustomizationStatus.vue";
import { useCustomizations } from "../composables/customizations";
import ServerReachability from "./ServerReachability.vue";
import ConversationQueryEditor from "./ConversationQueryEditor.vue";
import Button from "primevue/button";
import ContextMenu from "primevue/contextmenu";
import type { MenuItem } from "primevue/menuitem";
import { navMenuPt } from "./navMenu";
import { projectViewPath, useWorkspace } from "../composables/workspace";
import { workspaceApi, type Project } from "../../services/workspace";
import DatePicker from "primevue/datepicker";
import Popover from "primevue/popover";
import {
  DrawerCtxKey,
  type GroupBy,
  parseTags,
  ROW_SIZES,
  type RowSize,
} from "./conversationDrawerShared";
import { foldedProjectMark } from "../../utils/workingConversations";
import { useConversationActivity } from "../composables/conversationActivity";
import { bulkDismissal, dismissalError, dismissInput, pendingUndo } from "../composables/inputDismissals";
import type { EphemeralTerminal } from "./terminalTypes";
import {
  UNTAGGED_TERM,
  compareTagGroupKeys,
  completeTermInQuery,
  filterConversationsByQuery,
  formatTagTerm,
  formatUserTerm,
  matchTags,
  offeredTags,
  parseSearchQuery,
  queryHasTagFilter,
  rankExactMatchFirst,
  removeTagFromQuery,
  removeUnattributedFromQuery,
  removeUntaggedFromQuery,
  removeUserFromQuery,
  startFilterTermInQuery,
  tagGroupKey,
  tagGroupLabel,
  tagMatchesQuery,
  toggleTagInQuery,
  toggleUnreadInQuery,
} from "../../utils/tagFilter";
import type { OfferedTag, ParsedQuery } from "../../utils/tagFilter";
import { perfCount } from "../../utils/perf";
import { errorMessage } from "../../utils/errorMessage";

const props = defineProps<{
  isOpen: boolean;
  isCollapsed: boolean;
  conversations: ConversationWithState[];
  readMarksReady: boolean;
  // All live terminals, used to badge conversations that have more than one
  // terminal pinned to them.
  ephemeralTerminals: EphemeralTerminal[];
  currentConversationId: string | null;
  /** The projects of the composer's rows, which the workspace lists only
   * once their conversations exist in them (see composerProjects). */
  composerProjects: ReadonlyMap<string, string>;
  viewedConversation?: Conversation | null;
  showActiveTrigger?: number;
  messageSentTrigger?: number;
  markUnread: (id: string) => Promise<void>;
}>();

const emit = defineEmits<{
  (e: "open"): void;
  (e: "close"): void;
  (e: "toggle-collapse"): void;
  (e: "select-conversation", c: Conversation, question?: number): void;
  (e: "new-conversation"): void;
  (e: "removed", id: string, next?: Conversation | null): void;
  (e: "unarchived", c: Conversation): void;
  (e: "renamed", c: Conversation): void;
}>();

const { t } = useI18n();
const workspace = useWorkspace();
const customizations = useCustomizations();
// Shelley restarts into a build (asked to, or by itself once idle): while it
// is unreachable that's what the drawer says.
const restarting = computed(() =>
  customizations.entries.value.some(
    (entry) => entry.status === "restarting" || entry.auto_restart === "pending",
  ),
);
const customizationByConversation = computed(
  () => new Map(customizations.entries.value.map((entry) => [entry.conversation_id, entry])),
);
const customizationFor = (id: string) => customizationByConversation.value.get(id);
const rowError = ref("");
watch(dismissalError, (message) => { rowError.value = message; });
const activity = useConversationActivity(() => props.conversations);
// On phones, tapping a mark opens the chat just like tapping the title.
const compactInput = window.matchMedia("(max-width: 768px), (pointer: coarse)");
const showAttentionPopovers = ref(!compactInput.matches);
function updateAttentionPopovers() {
  showAttentionPopovers.value = !compactInput.matches;
}
compactInput.addEventListener("change", updateAttentionPopovers);
onUnmounted(() => compactInput.removeEventListener("change", updateAttentionPopovers));
// The project whose view the main pane shows, or null.
const shownProjectId = computed(() => workspace.projectView.value?.id ?? null);
// Clicking a project's name shows its view; a modified or middle click opens
// it in a new tab, as a link does.
function selectProject(e: MouseEvent, project: Project | null) {
  if (!project || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  workspace.openProject(project);
}

// --- URL / modified-click helpers ---
function conversationUrl(conversation: Conversation): string | null {
  if (!conversation.slug) return null;
  return `/c/${conversation.slug}`;
}
function handleModifiedClick(e: MouseEvent, conversation: Conversation): boolean {
  if (!(e.metaKey || e.ctrlKey || e.shiftKey)) return false;
  const url = conversationUrl(conversation);
  if (!url) return false;
  e.preventDefault();
  e.stopPropagation();
  window.open(url, "_blank", "noopener");
  return true;
}
function handleAuxClick(e: MouseEvent, conversation: Conversation) {
  if (e.button !== 1) return;
  const url = conversationUrl(conversation);
  if (!url) return;
  e.preventDefault();
  e.stopPropagation();
  window.open(url, "_blank", "noopener");
}

// --- State ---
const showArchived = ref(false);
// Naming a new project shows its row, in the project list.
const namingProject = computed(() => workspace.namingProject.value && !showArchived.value);
watch(workspace.namingProject, (naming) => {
  if (!naming) return;
  showArchived.value = false;
  emit("open");
  if (props.isCollapsed) emit("toggle-collapse");
});
async function createProject(name: string) {
  await workspaceApi.createProject({
    name,
    instructions: "",
    cwd: "",
    actions: [],
    repos: [],
    vm: null,
  });
  await workspace.refresh();
}
const archivedConversations = ref<ConversationWithParticipants[]>([]);
const loadingArchived = ref(false);
const searchQuery = ref("");
const searchOpen = ref(false);
const activityFilter = ref<{ mode: "active" | "inactive"; days: number; label: string } | null>(
  null,
);
const activityPopover = ref<InstanceType<typeof Popover> | null>(null);
const activityPeriods = [
  { days: 1, short: "1d", recent: "Past day" },
  { days: 7, short: "1w", recent: "Past week" },
  { days: 30, short: "1mo", recent: "Past month" },
];
function setActivity(filter: typeof activityFilter.value) {
  activityFilter.value = filter;
  activityPopover.value?.hide();
  tagMenuConversationSnapshot.value = null;
  cancelSelection();
}
const selectionMode = ref(false);
const selectionIds = ref(new Set<string>());
const bulkBusy = ref(false);
const bulkStatus = ref("");
const bulkUndo = shallowRef<(() => Promise<void>) | null>(null);
let lastSelectionId: string | null = null;
function startSelection() {
  editingId.value = null;
  tagEditorId.value = null;
  pendingDeleteId.value = null;
  contextMenuId.value = null;
  selectionMode.value = true;
}
function cancelSelection() {
  if (bulkBusy.value) return;
  selectionMode.value = false;
  selectionIds.value = new Set();
  lastSelectionId = null;
}
function toggleSelection(event: MouseEvent | KeyboardEvent, conversation: Conversation) {
  if (bulkBusy.value || !selectableIds.value.has(conversation.conversation_id)) return;
  const id = conversation.conversation_id;
  const next = new Set(selectionIds.value);
  const ordered = flatVisualOrder.filter((c) => selectableIds.value.has(c.conversation_id));
  const from = ordered.findIndex((c) => c.conversation_id === lastSelectionId);
  const to = ordered.findIndex((c) => c.conversation_id === id);
  if (event.shiftKey && from >= 0 && to >= 0) {
    ordered
      .slice(Math.min(from, to), Math.max(from, to) + 1)
      .forEach((c) => next.add(c.conversation_id));
  } else if (next.has(id)) next.delete(id);
  else next.add(id);
  selectionIds.value = next;
  lastSelectionId = id;
}
function toggleSelectAll() {
  if (bulkBusy.value) return;
  selectionIds.value = allSelected.value ? new Set() : new Set(selectableIds.value);
}
const selectedDay = ref<Date | null>(null);
const dayCalendarRef = ref<InstanceType<typeof Popover> | null>(null);
const dayCalendarOpen = ref(false);
const selectedDayIsToday = computed(
  () => selectedDay.value?.getTime() === shiftLocalDay(new Date(), 0).getTime(),
);
const canPageForward = computed(
  () => selectedDay.value !== null && selectedDay.value < shiftLocalDay(new Date(), 0),
);
const selectedDayLabel = computed(() => {
  const day = selectedDay.value;
  if (!day) return "";
  if (selectedDayIsToday.value) return "Today";
  if (day.getTime() === shiftLocalDay(new Date(), -1).getTime()) return t("yesterday");
  return day.toLocaleDateString(undefined, {
    weekday: "short",
    month: "short",
    day: "numeric",
    ...(day.getFullYear() !== new Date().getFullYear() ? { year: "numeric" } : {}),
  });
});

function selectDay(day: Date | null) {
  selectedDay.value = day;
  dayCalendarRef.value?.hide();
  filterMenuDismissed.value = true;
  tagMenuConversationSnapshot.value = null;
}

function pageDay(offset: -1 | 1) {
  selectDay(shiftLocalDay(selectedDay.value ?? new Date(), offset));
}

const searchTooltip = computed(() => ({
  value: t("searchConversations"),
  disabled: window.matchMedia("(hover: none), (pointer: coarse)").matches,
}));
const queryEditorRef = ref<InstanceType<typeof ConversationQueryEditor> | null>(null);
const activeStructuredEdit = ref<ActiveStructuredQueryEdit | null>(null);
const ftsResults = ref<ConversationWithState[] | null>(null);
const searchResults = computed(() =>
  ftsResults.value === null
    ? null
    : mergeChapterResults<ConversationWithParticipants>(
        ftsResults.value,
        listPool.value,
        chapterScores.value,
      ),
);
const chapterIndex = ref<ChapterIndex>({});
let chapterLoad: Promise<void> | null = null;
let chaptersLoaded = false;
const chapterError = ref<string | null>(null);
const chapterScores = computed(() => scoreChapterIndex(chapterIndex.value, searchText.value));

async function loadSearchChapters() {
  if (chapterLoad) return chapterLoad;
  if (chaptersLoaded) return;
  chapterLoad = api
    .getConversationChapterIndex()
    .then((index) => {
      chapterIndex.value = index;
      chaptersLoaded = true;
      chapterError.value = null;
    })
    .finally(() => {
      chapterLoad = null;
    });
  return chapterLoad;
}

async function updateSearchChapters() {
  chaptersLoaded = false;
  if (!searchOpen.value) return;
  chapterError.value = null;
  try {
    await chapterLoad;
    chaptersLoaded = false;
    if (searchOpen.value) await loadSearchChapters();
  } catch (error) {
    chapterError.value = errorMessage(error);
  }
}
window.addEventListener("shelley-chapters-updated", updateSearchChapters);
const searching = ref(false);
const searchError = ref<string | null>(null);
const enhancing = ref(false);
const enhanceError = ref<string | null>(null);
let enhanceController: AbortController | null = null;
const enhanceDisabled = computed(
  () =>
    enhancing.value ||
    searching.value ||
    searchResults.value === null ||
    !!searchError.value ||
    !searchText.value.trim(),
);
function stopEnhancement() {
  enhanceController?.abort();
  enhanceController = null;
  enhancing.value = false;
}
function clearEnhancement() {
  stopEnhancement();
  enhanceError.value = null;
}
async function openEnhancement() {
  if (enhanceDisabled.value) return;
  emit("close");
  const controller = new AbortController();
  enhanceController = controller;
  enhanceError.value = null;
  enhancing.value = true;
  try {
    const result = await api.startSearchChat(
      searchText.value.trim(),
      showArchived.value,
      controller.signal,
      displayedConversations.value,
    );
    if (!controller.signal.aborted) emit("select-conversation", result.conversation);
  } catch (err) {
    if (!controller.signal.aborted) {
      enhanceError.value = err instanceof Error ? err.message : String(err);
      emit("open");
    }
  } finally {
    if (enhanceController === controller) {
      enhanceController = null;
      enhancing.value = false;
    }
  }
}
watch([searchQuery, showArchived], clearEnhancement);
let searchTimeout: ReturnType<typeof setTimeout> | null = null;
let searchSeq = 0;
let searchController: AbortController | null = null;
const SEARCH_DEBOUNCE_MS = 80;
const editingId = ref<string | null>(null);
const editingSlug = ref("");
const tagEditorId = ref<string | null>(null);
const tagInput = ref("");
const tagEditorRef = ref<HTMLElement | null>(null);
const tagInputRef = ref<HTMLInputElement | null>(null);
const expandedSubagents = ref<Set<string>>(new Set());
// Project groups are keyed by project id, which survives renames.
function projectGroupId(project: Project) {
  return `project:${project.id}`;
}
const NO_PROJECT = "__no_project__";
// Explicit fold choices by project group id (true = collapsed), kept across
// reloads. Without one, a project is folded exactly while it has no rows. A
// project's first conversation clears its choice, so the new conversation always
// shows. Only the active, unfiltered list shows empty projects; archived and
// filtered views drop them.
const groupFoldChoices = ref(loadProjectFolds(localStorage));
watch(groupFoldChoices, (folds) => saveProjectFolds(folds, localStorage));
// Deleted projects' choices go, and so do those of projects whose first active
// conversation arrived, so it shows. Arrivals are counted in the workspace,
// which lists every project's conversations at once: the conversation list
// may load after it.
let activeCounts: Map<string, number> | null = null;
watch(
  workspace.data,
  (data) => {
    if (!data) return;
    const ids = new Map(data.projects.map((project) => [project.name, projectGroupId(project)]));
    const counts = new Map([...ids.values()].map((id) => [id, 0]));
    for (const conversation of data.conversations) {
      const id = ids.get(conversation.project);
      if (id && !conversation.archived) counts.set(id, counts.get(id)! + 1);
    }
    const previous = activeCounts;
    activeCounts = counts;
    const keep = (id: string) =>
      id === NO_PROJECT || (counts.has(id) && !(previous?.get(id) === 0 && counts.get(id)! > 0));
    const next = new Map([...groupFoldChoices.value].filter(([id]) => keep(id)));
    if (next.size !== groupFoldChoices.value.size) groupFoldChoices.value = next;
  },
  { immediate: true },
);
// "project" groups by project (see the workspace).
const preferredGroup = ref<GroupBy>(
  (() => {
    const stored = localStorage.getItem("shelley-group-by");
    if (stored === null || stored === "priority") return "priority";
    return stored === "cwd" ||
      stored === "git_repo" ||
      stored === "tag" ||
      stored === "participants" ||
      stored === "daily" ||
      stored === "project"
      ? stored
      : "none";
  })(),
);
const groupBy = computed<GroupBy>(() =>
  preferredGroup.value === "priority" && !activity.judged.value ? "none" : preferredGroup.value,
);
if (groupBy.value === "daily") selectedDay.value = shiftLocalDay(new Date(), 0);
// Kept per browser.
const savedRowSize = localStorage.getItem("shelley-row-size");
const preferredRowSize = ref(ROW_SIZES.find((size) => size === savedRowSize));
const rowSize = computed<RowSize>({
  get: () => preferredRowSize.value ?? (groupBy.value === "priority" ? "short" : "full"),
  set(size) {
    preferredRowSize.value = size;
    localStorage.setItem("shelley-row-size", size);
  },
});
const collapsedGroups = ref(loadCollapsedGroups(localStorage));
watch(collapsedGroups, (groups) => saveCollapsedGroups(groups, localStorage));
const focusStorage = "shelley-focused-conversations";
const focused = shallowRef(new Set((localStorage.getItem(focusStorage) || "").split(",").filter(Boolean)));
function toggleFocus(id: string) {
  const next = new Set(focused.value);
  if (!next.delete(id)) next.add(id);
  focused.value = next;
  localStorage.setItem(focusStorage, [...next].join(","));
}
const groupMenuOpen = ref(false);
const resortKey = ref(0);
const seenIds = ref<Set<string> | null>(null);
const copiedConvId = ref<string | null>(null);
const pendingDeleteId = ref<string | null>(null);
const pendingDeleteRef = ref<HTMLElement | null>(null);
const groupMenuRef = ref<HTMLElement | null>(null);
// Tag filter (see utils/tagFilter.ts). The selection is parsed out of the
// search query, which is the single source of truth.
const parsedQuery = computed(() =>
  parseSearchQuery(
    activeStructuredEdit.value
      ? omitStructuredQueryEdit(searchQuery.value, activeStructuredEdit.value)
      : searchQuery.value,
  ),
);
const selectedTags = computed(() => parsedQuery.value.tags);
const selectedUsers = computed(() => parsedQuery.value.users);
const searchText = computed(() => parsedQuery.value.text);
const activeTagPrefix = computed(() =>
  activeStructuredEdit.value
    ? activeStructuredEdit.value.kind === "tag"
      ? activeStructuredEdit.value.prefix
      : null
    : parsedQuery.value.activeTagPrefix,
);
const activeUserPrefix = computed(() =>
  activeStructuredEdit.value
    ? activeStructuredEdit.value.kind === "user"
      ? activeStructuredEdit.value.prefix
      : null
    : parsedQuery.value.activeUserPrefix,
);
const currentUserEmail = window.__SHELLEY_INIT__?.user_email;
const activeParticipantConversations = computed(() =>
  props.conversations.filter((conversation) => !conversation.parent_conversation_id),
);
// Multiplayer capability is read off the active list alone: archived rows and
// search hits arrive asynchronously and would otherwise flip the participant
// UI (and the seed watcher below) on and off as the user browses. Without a
// current email, a conversation that itself has several participants is
// evidence enough to show badges and the user picker.
const multipleParticipantsAvailable = computed(
  () =>
    hasOtherParticipant(activeParticipantConversations.value, currentUserEmail) ||
    hasMultiParticipantConversation(activeParticipantConversations.value),
);
// "Group by participants" is offered only when some conversation actually has
// several participants; a list of disjoint single-user conversations has
// nothing to group by.
const groupByOptions = computed(() => {
  const options: GroupBy[] = ["none", "cwd", "git_repo", "tag", "daily", "project"];
  if (activity.judged.value) options.unshift("priority");
  if (hasMultiParticipantConversation(activeParticipantConversations.value)) options.push("participants");
  return options;
});
let participantDefaultsSeeded = false;
watch(
  multipleParticipantsAvailable,
  (available) => {
    if (!available || participantDefaultsSeeded || !currentUserEmail?.trim()) return;
    participantDefaultsSeeded = true;
    if (searchQuery.value !== "") return;
    searchQuery.value = `${formatUserTerm(currentUserEmail)} `;
  },
  { immediate: true },
);
const structuredFiltersActive = computed(
  () =>
    selectedUsers.value.length > 0 ||
    parsedQuery.value.includeUnattributed ||
    parsedQuery.value.unreadOnly ||
    queryHasTagFilter(parsedQuery.value),
);
const searchToolbarActive = computed(
  () =>
    searchOpen.value ||
    structuredFiltersActive.value ||
    searchText.value.trim() !== "",
);
const highlightIndex = ref(0);
const searchWrapRef = ref<HTMLElement | null>(null);
const renameInputRef = ref<HTMLInputElement | null>(null);
let copyTimeout: ReturnType<typeof setTimeout> | null = null;

// Stable-order refs (mirror React useRef).
let topOrder: string[] = [];
let archivedOrder: string[] = [];
let subagentOrder: Record<string, string[]> = {};
let groupOrder: Record<string, string[]> = {};
let groupKeysOrder: string[] = [];
let flatVisualOrder: Conversation[] = [];
let lastResortKey = 0;
const draftLabelsPinned: Record<string, number> = {};

function resetOrderRefsForResort() {
  if (lastResortKey !== resortKey.value) {
    topOrder = [];
    archivedOrder = [];
    subagentOrder = {};
    groupOrder = {};
    groupKeysOrder = [];
    lastResortKey = resortKey.value;
  }
}

// --- Outside-click handlers (attached only while their popover is open) ---
function onGroupMenuOutside(e: MouseEvent) {
  if (groupMenuRef.value && !groupMenuRef.value.contains(e.target as Node)) {
    groupMenuOpen.value = false;
  }
}
watch(groupMenuOpen, (open) => {
  if (open) document.addEventListener("mousedown", onGroupMenuOutside);
  else document.removeEventListener("mousedown", onGroupMenuOutside);
});

function onPendingDeleteOutside(e: MouseEvent) {
  if (pendingDeleteRef.value && !pendingDeleteRef.value.contains(e.target as Node)) {
    pendingDeleteId.value = null;
  }
}
watch(pendingDeleteId, (id) => {
  if (id) document.addEventListener("mousedown", onPendingDeleteOutside);
  else document.removeEventListener("mousedown", onPendingDeleteOutside);
});

function onTagEditorOutside(e: MouseEvent) {
  const target = e.target as Node;
  if (tagEditorRef.value && tagEditorRef.value.contains(target)) return;
  // The tag-editor suggestion dropdown is teleported to <body>, so it sits
  // outside tagEditorRef; a click on one of its options must not be read as
  // "outside" and close the editor.
  if ((target as Element)?.closest?.(".tag-editor-menu")) return;
  tagEditorId.value = null;
  tagInput.value = "";
}
watch(tagEditorId, (id) => {
  if (id) document.addEventListener("mousedown", onTagEditorOutside);
  else document.removeEventListener("mousedown", onTagEditorOutside);
});

// Load archived when the archived view is first opened.
watch(showArchived, (sa) => {
  if (sa && archivedConversations.value.length === 0) {
    void loadArchivedConversations();
  }
  if (searchText.value.trim()) {
    ftsResults.value = null;
    void refreshSearchResults();
  }
});

async function fetchSearchResults(query: string, seq: number) {
  searchController?.abort();
  const controller = new AbortController();
  searchController = controller;
  try {
    const scopes = showArchived.value ? [true] : [false];
    const [scopedResults] = await Promise.all([
      Promise.all(
        scopes.map((archived) => api.searchConversationsFTS(query, controller.signal, archived)),
      ),
      loadSearchChapters(),
    ]);
    if (!controller.signal.aborted && seq === searchSeq) {
      ftsResults.value = scopedResults.flat();
    }
  } catch (error) {
    if (controller.signal.aborted || seq !== searchSeq) return;
    ftsResults.value = [];
    searchError.value = error instanceof Error ? error.message : String(error);
  } finally {
    if (searchController === controller) searchController = null;
    if (seq === searchSeq) searching.value = false;
  }
}

// Debounced FTS search within the current archive view. Only the free
// text goes to the server; `tag:` terms are applied client-side.
watch(searchText, () => {
  ftsResults.value = null;
  searchError.value = null;
  searchController?.abort();
  if (searchTimeout) {
    clearTimeout(searchTimeout);
    searchTimeout = null;
  }
  const seq = ++searchSeq;
  const query = searchText.value.trim();
  if (!query) {
    ftsResults.value = null;
    searching.value = false;
    return;
  }
  searching.value = true;
  searchTimeout = setTimeout(() => void fetchSearchResults(query, seq), SEARCH_DEBOUNCE_MS);
});

async function refreshSearchResults() {
  const query = searchText.value.trim();
  if (!query) return;
  if (searchTimeout) {
    clearTimeout(searchTimeout);
    searchTimeout = null;
  }
  ftsResults.value = null;
  searchError.value = null;
  searching.value = true;
  await fetchSearchResults(query, ++searchSeq);
}

// Switch back to active conversations when triggered externally.
watch(
  () => props.showActiveTrigger,
  (trigger) => {
    if (trigger && trigger > 0) showArchived.value = false;
  },
);

watch(
  () => props.messageSentTrigger,
  () => {
    if (groupBy.value === "daily") selectDay(shiftLocalDay(new Date(), 0));
  },
);

// Bucket subagents under their parent.
const subagentsByParent = computed<Record<string, ConversationWithState[]>>(() => {
  perfCount("drawer.subagentsByParent");
  resetOrderRefsForResort();
  void resortKey.value;
  const out: Record<string, ConversationWithState[]> = {};
  for (const conv of props.conversations) {
    if (conv.parent_conversation_id) {
      (out[conv.parent_conversation_id] ||= []).push(conv);
    }
  }
  const nextOrder: Record<string, string[]> = {};
  for (const key of Object.keys(out)) {
    const sorted = sortConversationsByBucket(out[key]);
    const { items, order } = applyStableOrder(sorted, subagentOrder[key] || []);
    out[key] = items;
    nextOrder[key] = order;
  }
  subagentOrder = nextOrder;
  return out;
});

// Track which ids exist so newly-added rows animate in.
watch(
  [() => props.conversations, archivedConversations],
  () => {
    const ids = new Set<string>();
    for (const c of props.conversations) ids.add(c.conversation_id);
    for (const c of archivedConversations.value) ids.add(c.conversation_id);
    const prev = seenIds.value;
    if (prev && prev.size === ids.size) {
      let same = true;
      for (const id of ids) {
        if (!prev.has(id)) {
          same = false;
          break;
        }
      }
      if (same) return;
    }
    seenIds.value = ids;
  },
  { immediate: true },
);

// Auto-expand the parent when viewing one of its subagents.
watch(
  [() => props.viewedConversation, showArchived],
  () => {
    const parentId = props.viewedConversation?.parent_conversation_id;
    if (!showArchived.value && parentId && !expandedSubagents.value.has(parentId)) {
      expandedSubagents.value = new Set([...expandedSubagents.value, parentId]);
    }
  },
  { immediate: true },
);

function toggleSubagents(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  const next = new Set(expandedSubagents.value);
  if (next.has(conversationId)) next.delete(conversationId);
  else next.add(conversationId);
  expandedSubagents.value = next;
}

async function markConversationUnread(id: string) {
  try {
    rowError.value = "";
    await props.markUnread(id);
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}

async function loadArchivedConversations() {
  loadingArchived.value = true;
  try {
    rowError.value = "";
    archivedConversations.value = await api.getArchivedConversations();
  } catch (err) {
    rowError.value = errorMessage(err);
  } finally {
    loadingArchived.value = false;
  }
}

const formatCwdForDisplay = tildifyPath;

function workingDirectory(c: Conversation): { text: string; title: string } | null {
  const data = workspace.data.value;
  const vm = data?.vms.find(
    (v) =>
      !v.replaced &&
      (v.conversation_id === c.conversation_id || v.conversation_id === c.parent_conversation_id),
  );
  if (vm?.dir)
    return { text: `${vm.vm_name}:${tildifyPath(vm.dir)}`, title: `${vm.vm_name}:${vm.dir}` };
  if (!c.cwd) return null;
  return { text: formatCwdForDisplay(c.cwd) ?? c.cwd, title: c.cwd };
}

// --- Archive / unarchive / delete ---
async function handleArchive(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  const nextConversation = neighborAfterRemoval(flatVisualOrder, conversationId);
  try {
    rowError.value = "";
    await api.archiveConversation(conversationId);
    emit("removed", conversationId, nextConversation);
    if (showArchived.value) void loadArchivedConversations();
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
async function handleUnarchive(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  try {
    rowError.value = "";
    const conversation = await api.unarchiveConversation(conversationId);
    archivedConversations.value = archivedConversations.value.filter(
      (c) => c.conversation_id !== conversationId,
    );
    emit("unarchived", conversation);
    if (searchText.value.trim()) void refreshSearchResults();
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
function handleDeleteClick(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  pendingDeleteId.value = conversationId;
}
async function handleConfirmDelete(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  pendingDeleteId.value = null;
  const nextConversation = neighborAfterRemoval(flatVisualOrder, conversationId);
  try {
    rowError.value = "";
    // The composer's placeholder has nothing saved to delete.
    if (conversationId !== COMPOSER_ROW_ID) await api.deleteConversation(conversationId);
    archivedConversations.value = archivedConversations.value.filter(
      (c) => c.conversation_id !== conversationId,
    );
    emit("removed", conversationId, nextConversation);
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
function handleCancelDelete(e: MouseEvent) {
  e.stopPropagation();
  pendingDeleteId.value = null;
}

async function refreshConversationSnapshots(updated: Conversation) {
  const refreshes: Promise<void>[] = [];
  if (searchText.value.trim()) refreshes.push(refreshSearchResults());
  if (
    showArchived.value ||
    archivedConversations.value.some((c) => c.conversation_id === updated.conversation_id)
  ) {
    refreshes.push(loadArchivedConversations());
  }
  await Promise.all(refreshes);
}

// --- Tags ---
function pinnedFirst(rows: ConversationWithState[]) {
  const pinned: ConversationWithState[] = [];
  const rest: ConversationWithState[] = [];
  for (const row of rows) {
    (parseTags(row).includes("pin") ? pinned : rest).push(row);
  }
  return pinned.concat(rest);
}

async function setPinned(id: string, add: boolean) {
  try {
    rowError.value = "";
    const updated = await api.editConversationTags(id, [{ tag: "pin", add }]);
    emit("renamed", updated);
    await refreshConversationSnapshots(updated);
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}

function handleOpenTagEditor(e: MouseEvent, conversationId: string) {
  e.stopPropagation();
  tagEditorId.value = tagEditorId.value === conversationId ? null : conversationId;
  tagInput.value = "";
  setTimeout(() => tagInputRef.value?.focus(), 0);
}
async function saveTags(conversationId: string, tags: string[]) {
  const normalized: string[] = [];
  const seen = new Set<string>();
  for (const tag of tags) {
    const trimmed = tag.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    normalized.push(trimmed);
  }
  try {
    rowError.value = "";
    const updated = await api.updateConversationTags(conversationId, normalized);
    emit("renamed", updated);
    await refreshConversationSnapshots(updated);
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
async function handleAddTag(conversation: Conversation, tag?: string) {
  const value = (tag ?? tagInput.value).trim().replace(/^#+/, "");
  if (!value) return;
  const current = parseTags(conversation);
  if (current.includes(value)) {
    tagInput.value = "";
    return;
  }
  tagInput.value = "";
  await saveTags(conversation.conversation_id, [...current, value]);
}
// The row tag editor's dropdown: existing tags matching what's typed anywhere
// in their text, ranked best-first, minus the conversation's own tags. A
// typed leading `#` is not part of any stored tag, so it's stripped before
// matching.
function matchTagOffers(conversation: Conversation, typed: string): OfferedTag[] {
  const hashes = /^#+/.exec(typed)?.[0] ?? "";
  return matchTags(
    [...props.conversations, ...archivedConversations.value],
    typed.slice(hashes.length),
    parseTags(conversation),
  );
}
async function handleRemoveTag(conversation: Conversation, tag: string) {
  const current = parseTags(conversation);
  await saveTags(
    conversation.conversation_id,
    current.filter((tg) => tg !== tag),
  );
}

// Archived conversations' VMs that cleanup failed to delete or deliberately kept;
// their conversations are out of sight, so their projects show why.
function vmCleanupIssues(project: string | undefined) {
  const data = workspace.data.value;
  if (!data || !project) return [];
  const memberships = new Map(data.conversations.map((c) => [c.conversation_id, c.project]));
  return data.vms.filter(
    (vm) =>
      vm.conversation_archived &&
      vm.error &&
      (vm.status === "deleting" || vm.status === "kept") &&
      memberships.get(vm.conversation_id) === project,
  );
}

// --- Row actions ---
// Archiving a conversation that owns a VM deletes the VM, so it asks first.
function archive(e: MouseEvent, id: string) {
  void workspace.confirmArchive(id, () => handleArchive(e, id));
}
// The ⋯ and right-click menu; no Assistant can move to a project.
function conversationActions(conversation: Conversation): MenuItem[] {
  const id = conversation.conversation_id;
  const rename: MenuItem = {
    label: t("rename"),
    icon: "pi pi-pencil",
    command: ({ originalEvent }) => handleStartRename(originalEvent as MouseEvent, conversation),
  };
  // Search results lack the unread overlay, so ask the list.
  const markUnread: MenuItem[] = unreadConversationIds.value.has(id)
    ? []
    : [
        {
          label: t("markUnread"),
          icon: "pi pi-envelope",
          command: () => void markConversationUnread(id),
        },
      ];
  const currentRow = props.conversations.find((c) => c.conversation_id === id);
  if (currentRow && activity.mark(id) === "input") {
    markUnread.unshift({
      label: "Dismiss request",
      icon: "pi pi-times",
      command: () => dismissInput(currentRow),
    });
  }
  if (groupBy.value === "priority" && !conversation.parent_conversation_id && !conversation.archived) {
    markUnread.unshift({
      label: focused.value.has(id) ? "Remove from focus" : "Keep in focus",
      icon: focused.value.has(id) ? "pi pi-bookmark-fill" : "pi pi-bookmark",
      command: () => toggleFocus(id),
    });
  }
  const note = workspace.archiveNote(id);
  const pinned = parseTags(conversation).includes("pin");
  const items: MenuItem[] = [
    {
      label: t(pinned ? "unpin" : "pin"),
      icon: "pi pi-thumbtack",
      command: () => void setPinned(id, !pinned),
    },
    {
      label: note ? `${t("archive")}…` : t("archive"),
      icon: "pi pi-inbox",
      class: note ? "drawer-menu-danger" : undefined,
      command: ({ originalEvent }) => archive(originalEvent as MouseEvent, id),
    },
    rename,
    {
      label: t("editTags"),
      icon: "pi pi-tag",
      command: ({ originalEvent }) => handleOpenTagEditor(originalEvent as MouseEvent, id),
    },
    ...markUnread,
  ];
  const current = workspace.projectFor(id);
  const targets = workspace.data.value?.projects.filter((p) => p.name !== current?.name) ?? [];
  // The server moves only a person's own top-level conversations, while
  // idle and without a running action, nor the Assistant (db.MoveConversation).
  if (
    !workspace.isAssistant(id) &&
    conversation.user_initiated &&
    !conversation.parent_conversation_id &&
    !conversation.external_conversation_id &&
    targets.length
  ) {
    const working = workingIds.value.has(id);
    const acting = !!workspace.data.value?.runs.some(
      (run) => run.conversation_id === id && run.status === "running",
    );
    items.push({
      label: t("moveToProject"),
      icon: "pi pi-folder",
      disabled: working || acting,
      note: working ? t("waitUntilIdle") : acting ? t("waitForRunningAction") : undefined,
      items: targets.map((target) => ({
        label: target.name,
        command: () => void moveConversation(id, target.name),
      })),
    });
  }
  return items;
}

const workingIds = activity.workingIds;
async function moveConversation(id: string, project: string) {
  try {
    await workspaceApi.moveConversation(id, project);
    await workspace.refresh();
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
// One right-click menu serves every row; opening it on another row moves it.
const contextMenuRef = ref<InstanceType<typeof ContextMenu> | null>(null);
const contextMenuId = ref<string | null>(null);
const contextMenuItems = shallowRef<MenuItem[]>([]);
function openContextMenu(e: MouseEvent, conversation: Conversation) {
  // PrimeVue closes it only on a click. A right-click elsewhere should too;
  // one on a row never gets here, as show() stops its propagation.
  document.addEventListener("contextmenu", hideContextMenu);
  contextMenuItems.value = conversationActions(conversation);
  contextMenuId.value = conversation.conversation_id;
  contextMenuRef.value?.show(e);
}
function hideContextMenu() {
  if (contextMenuId.value !== null) contextMenuRef.value?.hide();
}
function onContextMenuHide() {
  contextMenuId.value = null;
  document.removeEventListener("contextmenu", hideContextMenu);
}

// --- Rename ---
function handleStartRename(e: MouseEvent, conversation: Conversation) {
  e.stopPropagation();
  editingId.value = conversation.conversation_id;
  editingSlug.value = conversation.slug || "";
  setTimeout(() => renameInputRef.value?.select(), 0);
}
async function handleRename(conversationId: string) {
  if (editingId.value !== conversationId) return;
  const sanitized = titleSlug(editingSlug.value);
  if (!sanitized) {
    editingId.value = null;
    return;
  }
  const isDuplicate = [...props.conversations, ...archivedConversations.value].some(
    (c) => c.slug === sanitized && c.conversation_id !== conversationId,
  );
  if (isDuplicate) {
    rowError.value = t("duplicateName");
    return;
  }
  editingId.value = null;
  try {
    rowError.value = "";
    const updated = await api.renameConversation(conversationId, sanitized);
    emit("renamed", updated);
    await refreshConversationSnapshots(updated);
  } catch (err) {
    rowError.value = errorMessage(err);
  }
}
function handleRenameKeyDown(e: KeyboardEvent, conversationId: string) {
  if (isImeComposing(e)) return;
  if (e.key === "Enter") {
    e.preventDefault();
    void handleRename(conversationId);
  } else if (e.key === "Escape") {
    editingId.value = null;
  }
}

function handleCopyGitHash(e: MouseEvent, hash: string, convId: string) {
  e.stopPropagation();
  navigator.clipboard
    .writeText(hash)
    .then(() => {
      copiedConvId.value = convId;
      if (copyTimeout) clearTimeout(copyTimeout);
      copyTimeout = setTimeout(() => (copiedConvId.value = null), 1500);
    })
    .catch(() => {});
}

function projectGroupCollapsed(group: { id: string; conversations: unknown[] }) {
  if (searchingProjects.value) return searchFolds.value.get(group.id) ?? false;
  return groupFoldChoices.value.get(group.id) ?? group.conversations.length === 0;
}

function toggleProjectGroup(group: { id: string; conversations: unknown[] }) {
  const folds = searchingProjects.value ? searchFolds : groupFoldChoices;
  folds.value = new Map(folds.value).set(group.id, !projectGroupCollapsed(group));
}

function handleGroupByChange(value: GroupBy) {
  if (value !== groupBy.value) resortKey.value++;
  preferredGroup.value = value;
  selectDay(value === "daily" ? shiftLocalDay(new Date(), 0) : null);
  localStorage.setItem("shelley-group-by", value);
  collapsedGroups.value = new Set();
}
function groupByLabel(value: GroupBy): string {
  const labels: Record<GroupBy, string> = {
    priority: "Priority",
    none: t("noGrouping"),
    project: t("groupByProject"),
    daily: "Daily",
    cwd: t("directory"),
    git_repo: t("gitRepo"),
    tag: t("tags"),
    participants: t("participants"),
  };
  return labels[value];
}
function rowSizeLabel(size: RowSize): string {
  const labels: Record<RowSize, string> = {
    short: t("rowSizeShort"),
    medium: t("rowSizeMedium"),
    full: t("rowSizeFull"),
  };
  return labels[size];
}
function toggleGroup(groupKey: string) {
  const next = new Set(collapsedGroups.value);
  if (next.has(groupKey)) next.delete(groupKey);
  else next.add(groupKey);
  collapsedGroups.value = next;
}

function toggleSearch() {
  if (bulkBusy.value) return;
  if (searchOpen.value) {
    closeSearch();
  } else {
    searchOpen.value = true;
    void nextTick(() => queryEditorRef.value?.focusEnd());
  }
}

function closeSearch() {
  queryEditorRef.value?.finishStructuredEdit();
  searchQuery.value = "";
  setActivity(null);
  searchOpen.value = false;
}

function clearSearchText() {
  const edit = activeStructuredEdit.value;
  queryEditorRef.value?.finishStructuredEdit();
  searchQuery.value = clearConversationQueryText(searchQuery.value, edit);
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

function clearSearch() {
  queryEditorRef.value?.finishStructuredEdit();
  searchQuery.value = "";
  setActivity(null);
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

function toggleUnreadFilter() {
  queryEditorRef.value?.finishStructuredEdit();
  searchQuery.value = toggleUnreadInQuery(searchQuery.value);
}

function startTagFilter() {
  filterMenuDismissed.value = false;
  searchQuery.value = startFilterTermInQuery(searchQuery.value, "tag:");
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

function startUserFilter() {
  filterMenuDismissed.value = false;
  searchQuery.value = startFilterTermInQuery(searchQuery.value, "user:");
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

function onSearchKeyDown(e: KeyboardEvent) {
  if (isImeComposing(e)) return;
  const offers = tagMenuOpen.value
    ? visibleOfferedTags.value
    : userMenuOpen.value
      ? visibleOfferedUsers.value
      : [];
  // While a filter dropdown is up it owns the arrows and Enter.
  if (filterMenuOpen.value && offers.length > 0) {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      highlightIndex.value = (highlightIndex.value + 1) % offers.length;
      return;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      highlightIndex.value = (highlightIndex.value - 1 + offers.length) % offers.length;
      return;
    }
    const activeEditRaw = activeStructuredEdit.value
      ? searchQuery.value.slice(activeStructuredEdit.value.start, activeStructuredEdit.value.end)
      : "";
    const quotedTag =
      tagMenuOpen.value &&
      (/^tag:"/i.test(activeEditRaw) || /(?:^|\s)tag:"[^"]*$/i.test(searchQuery.value));
    const spaceCompletes =
      e.key === " " &&
      !quotedTag &&
      (userMenuOpen.value
        ? (activeUserPrefix.value?.trim().length ?? 0) > 0
        : (activeTagPrefix.value?.trim().length ?? 0) > 0);
    if (e.key === "Enter" || e.key === "Tab" || spaceCompletes) {
      e.preventDefault();
      const pick = offers[highlightIndex.value];
      if (pick) {
        if (userMenuOpen.value) chooseUser(pick.term);
        else chooseTerm(pick.term);
      }
      return;
    }
  }
  if (e.key === "Escape") {
    e.preventDefault();
    if (selectionMode.value) {
      e.stopPropagation();
      cancelSelection();
      return;
    }
    // Escape peels one layer at a time: dropdown, visible input, then box.
    if (filterMenuOpen.value) {
      filterMenuDismissed.value = true;
    } else if (
      searchText.value ||
      activeTagPrefix.value !== null ||
      activeUserPrefix.value !== null
    ) {
      clearSearchText();
    } else {
      closeSearch();
    }
  }
}

function onNewConversationClick(e: MouseEvent) {
  if (handleModifiedNavClick(e, "/new")) return;
  emit("new-conversation");
}

// --- Derived lists ---
const unreadConversationIds = computed(
  () => new Set(props.conversations.filter((c) => c.unread).map((c) => c.conversation_id)),
);
// Reading changes the styling immediately, not the position. Keep the slot
// until the next turn or an explicit re-sort, never the unread flag itself.
const inbox = computed<{ epoch: number; slots: Map<string, number>; held: boolean }>((previous) => {
  const epoch = resortKey.value;
  const slots = new Map<string, number>();
  let held = false;
  for (const c of props.conversations) {
    const id = c.conversation_id;
    const old = previous?.epoch === epoch ? previous.slots.get(id) : undefined;
    if (c.unread) {
      slots.set(id, c.last_attention_at ?? 0);
    } else if (old === (c.last_attention_at ?? 0) && !c.working) {
      slots.set(id, old);
      held = true;
    }
  }
  return { epoch, slots, held };
});

function filterUnread<T extends Conversation>(conversations: T[]): T[] {
  return parsedQuery.value.unreadOnly
    ? conversations.filter(
        (c) =>
          (showPriorityTools.value ? inbox.value.slots : unreadConversationIds.value).has(c.conversation_id) ||
          pendingUndo(c.conversation_id) ||
          activity.activity(c.conversation_id) !== null,
      )
    : conversations;
}

function filterDrawerQuery<T extends Conversation>(conversations: T[], query: ParsedQuery): T[] {
  const matches = filterUnread(filterConversationsByQuery(conversations, query));
  const activity = activityFilter.value;
  if (!activity) return matches;
  const cutoff = Date.now() - activity.days * 86_400_000;
  return matches.filter((c) =>
    activity.mode === "active"
      ? Date.parse(c.updated_at) > cutoff
      : Date.parse(c.updated_at) <= cutoff,
  );
}

const stableTopLevelConversations = computed(() => {
  perfCount("drawer.topLevel");
  resetOrderRefsForResort();
  void resortKey.value;
  const sorted = sortConversationsByBucket(
    props.conversations.filter(
      (c) => !c.parent_conversation_id,
    ),
  );
  const { items, order } = applyStableOrder(sorted, topOrder);
  topOrder = order;
  return pinnedFirst(items);
});

const priorityOrder = ["blocked", "unread", "active", "waiting", "rest"] as const;
type Priority = (typeof priorityOrder)[number];
function priorityKey(c: ConversationWithState): Priority {
  const id = c.conversation_id;
  if (activity.request(id)) return "blocked";
  const progress = activity.progress(id);
  if (progress === "turn") return "active";
  // Include interrupted turns and unread replies with no verdict or ongoing work.
  if (
    c.turn_interrupted ||
    (c.unread && (c.awaiting === "user" || (!c.awaiting && !progress)))
  ) return "unread";
  if (progress === "work") return "waiting";
  return progress ? "active" : "rest";
}

// Freeze only the sort key, before filtering. The first read snapshot
// establishes the initial unread ranks even if the list arrived first.
const prioritySlots = computed<{
  epoch: number;
  readMarksReady: boolean;
  slots: Map<string, Priority>;
}>((previous) => {
  const epoch = resortKey.value;
  const readMarksReady = props.readMarksReady;
  const prior =
    previous?.epoch === epoch && previous.readMarksReady === readMarksReady
      ? previous.slots
      : undefined;
  const slots = new Map<string, Priority>();
  for (const c of stableTopLevelConversations.value) {
    slots.set(c.conversation_id, prior?.get(c.conversation_id) ?? priorityKey(c));
  }
  return { epoch, readMarksReady, slots };
});
const orderedTopLevelConversations = computed(() => {
  const rows = stableTopLevelConversations.value;
  if (groupBy.value === "priority") {
    const { slots } = prioritySlots.value;
    const rank = (c: ConversationWithState) =>
      focused.value.has(c.conversation_id) ? -1 : priorityOrder.indexOf(slots.get(c.conversation_id)!);
    return [...rows].sort((a, b) => rank(a) - rank(b));
  }
  if (groupBy.value === "none" && activity.judged.value) {
    return pinnedFirst([...rows].sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at)));
  }
  return rows;
});
const matchingConversations = computed(() =>
  filterDrawerQuery(
    filterConversationsByParticipantQuery(
      filterConversationsByDay(orderedTopLevelConversations.value, selectedDay.value),
      selectedUsers.value,
      parsedQuery.value.includeUnattributed,
    ),
    parsedQuery.value,
  ),
);
const priorityChanged = computed(() =>
  matchingConversations.value.some(
    (c) => !focused.value.has(c.conversation_id) &&
      prioritySlots.value.slots.get(c.conversation_id) !== priorityKey(c),
  ),
);

const drawerBody = ref<HTMLElement | null>(null);
const requestsOnly = ref(false);
const showPriorityTools = computed(() =>
  activity.judged.value && !isSearching.value && !showArchived.value &&
  (groupBy.value === "priority" || groupBy.value === "none"),
);
const requests = computed(() =>
  matchingConversations.value.filter((c) => activity.request(c.conversation_id)),
);
const topLevelConversations = computed(() =>
  showPriorityTools.value && requestsOnly.value
    ? matchingConversations.value.filter((c) => activity.input(c.conversation_id) || pendingUndo(c.conversation_id))
    : matchingConversations.value,
);
function changeSort(mode: "priority" | "none") {
  if (mode !== groupBy.value) handleGroupByChange(mode);
  else resortKey.value++;
  drawerBody.value?.scrollTo(0, 0);
}
function toggleRequests() {
  requestsOnly.value = !requestsOnly.value;
  drawerBody.value?.scrollTo(0, 0);
}


const draftLabels = computed<Record<string, string>>(() => {
  const drafts = props.conversations.filter((c) => c.is_draft);
  const pinned = draftLabelsPinned;
  const used = new Set<number>();
  for (const d of drafts) {
    const n = pinned[d.conversation_id];
    if (n !== undefined) used.add(n);
  }
  const unpinned = drafts
    .filter((d) => pinned[d.conversation_id] === undefined)
    .sort((a, b) => (a.created_at < b.created_at ? -1 : 1));
  let next = 1;
  for (const d of unpinned) {
    while (used.has(next)) next++;
    pinned[d.conversation_id] = next;
    used.add(next);
  }
  const live = new Set(drafts.map((d) => d.conversation_id));
  for (const id of Object.keys(pinned)) {
    if (!live.has(id)) delete pinned[id];
  }
  const labels: Record<string, string> = {};
  for (const d of drafts) {
    const n = pinned[d.conversation_id];
    labels[d.conversation_id] = n === 1 ? "draft" : `draft ${n}`;
  }
  return labels;
});

// Listed with the active ones, a conversation the conversation list reports
// unarchived before the archived list drops it is listed once, as active.
const archivedRows = computed(() => {
  if (showArchived.value) return archivedConversations.value;
  const active = new Set(props.conversations.map((c) => c.conversation_id));
  return archivedConversations.value.filter((c) => !active.has(c.conversation_id));
});
const stableArchivedConversations = computed(() => {
  resetOrderRefsForResort();
  void resortKey.value;
  const sorted = sortConversationsByBucket(
    archivedRows.value,
  );
  const { items, order } = applyStableOrder(sorted, archivedOrder);
  archivedOrder = order;
  return filterDrawerQuery(
    filterConversationsByParticipantQuery(
      filterConversationsByDay(items, selectedDay.value),
      selectedUsers.value,
      parsedQuery.value.includeUnattributed,
    ),
    parsedQuery.value,
  );
});

// "Searching" means the FTS query is non-empty. A query of only `tag:` terms
// is a filter over the normal list, not a search — so the list keeps its
// grouping and ordering instead of collapsing into flat search results.
const isSearching = computed(() => searchText.value.trim().length > 0);
watch(showPriorityTools, (visible) => {
  if (!visible) requestsOnly.value = false;
});

// A search or filter shows every matching project unfolded, whatever its saved
// fold. Folding one then lasts only as long as the search: searchFolds, never
// saved, goes when it ends, and each project returns to its saved fold.
const searchingProjects = computed(
  () => isSearching.value || structuredFiltersActive.value,
);
const searchFolds = ref(new Map<string, boolean>());
watch(searchingProjects, () => (searchFolds.value = new Map()));

// The top-level rows the list shows before any search or filter.
const listPool = computed<ConversationWithParticipants[]>(() => {
  if (showArchived.value) return archivedRows.value;
  const active = props.conversations.filter((c) => !c.parent_conversation_id);
  return showArchived.value ? [...active, ...archivedRows.value] : active;
});

watch(searchOpen, () => void updateSearchChapters());

const calendarDayCounts = computed(() => {
  const pool = isSearching.value ? (searchResults.value ?? []) : listPool.value;
  const matches = filterDrawerQuery(
    filterConversationsByParticipantQuery(
      pool,
      selectedUsers.value,
      parsedQuery.value.includeUnattributed,
    ),
    parsedQuery.value,
  );
  const counts = new Map<string, number>();
  for (const conversation of matches) {
    const key = new Date(conversation.updated_at).toDateString();
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return counts;
});

function calendarDayCount(date: { year: number; month: number; day: number }): number {
  return calendarDayCounts.value.get(new Date(date.year, date.month, date.day).toDateString()) ?? 0;
}

// Keep the rows behind an open tag picker stable. Removing a selected tag can
// broaden a tiny result set into hundreds of conversations; mounting those
// rows while the picker is still open makes the chip click visibly stall.
// The picker options still recompute immediately, while the conversation list
// applies the broader filter once the picker closes or a replacement is chosen.
const tagMenuConversationSnapshot = shallowRef<(Conversation | ConversationWithState)[] | null>(
  null,
);
watch(
  () => parsedQuery.value.unreadOnly,
  () => (tagMenuConversationSnapshot.value = null),
);
const displayedConversations = computed<(Conversation | ConversationWithState)[]>(() => {
  if (filterMenuOpen.value && tagMenuConversationSnapshot.value) {
    return tagMenuConversationSnapshot.value;
  }
  // Search results apply the same predicate stack as active and archived
  // rows. Those lists establish stable order before filtering.
  if (isSearching.value)
    return filterDrawerQuery(
      filterConversationsByParticipantQuery(
        filterConversationsByDay(
          searchResults.value ?? [],
          selectedDay.value,
        ),
        selectedUsers.value,
        parsedQuery.value.includeUnattributed,
      ),
      parsedQuery.value,
    );
  if (showArchived.value) return stableArchivedConversations.value;
  return topLevelConversations.value;
});
const displayedConversationIds = computed(
  () => new Set(displayedConversations.value.map((conversation) => conversation.conversation_id)),
);
const selectableConversations = computed(() =>
  displayedConversations.value.filter(
    (c) => c.conversation_id !== COMPOSER_ROW_ID,
  ),
);
const selectableIds = computed(
  () => new Set(selectableConversations.value.map((c) => c.conversation_id)),
);
const selectedConversations = computed(() =>
  selectableConversations.value.filter((c) => selectionIds.value.has(c.conversation_id)),
);
const allSelected = computed(
  () =>
    selectableConversations.value.length > 0 &&
    selectedConversations.value.length === selectableConversations.value.length,
);
const canMoveSelection = computed(
  () =>
    selectedConversations.value.length > 0 &&
    !!workspace.data.value?.projects.length &&
    selectedConversations.value.every(
      (c) =>
        !workspace.isAssistant(c.conversation_id) &&
        c.user_initiated &&
        !c.parent_conversation_id &&
        !c.external_conversation_id &&
        !workingIds.value.has(c.conversation_id) &&
        !workspace.data.value?.runs.some(
          (run) => run.conversation_id === c.conversation_id && run.status === "running",
        ),
    ),
);
watch([searchQuery, showArchived], cancelSelection);
async function runBulk(action: () => Promise<void>): Promise<boolean> {
  if (bulkBusy.value) return false;
  bulkBusy.value = true;
  rowError.value = "";
  bulkStatus.value = "";
  bulkUndo.value = null;
  try {
    await action();
    return true;
  } catch (error) {
    rowError.value = errorMessage(error);
    return false;
  } finally {
    bulkBusy.value = false;
  }
}
async function undoBulk() {
  const undo = bulkUndo.value;
  if (!undo) return;
  if (await runBulk(undo)) bulkStatus.value = "Undone";
  else bulkUndo.value = undo;
}
function setBulkUndo(actions: (() => Promise<void>)[], refresh: () => Promise<void>) {
  const total = actions.length;
  bulkUndo.value = async () => {
    const progress = () => (bulkStatus.value = `${total - actions.length} of ${total} undone`);
    progress();
    try {
      while (actions.length) {
        await actions[0]!();
        actions.shift();
        progress();
      }
    } finally {
      await refresh();
    }
  };
}
async function applyBulkTags(changes: Record<string, boolean>): Promise<boolean> {
  const targets = [...selectedConversations.value];
  return runBulk(async () => {
    let updated: Conversation | null = null;
    let completed = 0;
    try {
      for (const conversation of targets) {
        const tags = new Set(parseTags(conversation));
        for (const [tag, enabled] of Object.entries(changes)) {
          if (enabled) tags.add(tag);
          else tags.delete(tag);
        }
        updated = await api.updateConversationTags(conversation.conversation_id, [...tags]);
        emit("renamed", updated);
        bulkStatus.value = `Tags updated on ${++completed} of ${targets.length} conversations`;
      }
    } finally {
      if (updated) await refreshConversationSnapshots(updated);
    }
    bulkStatus.value = `Tags updated on ${targets.length} conversations`;
  });
}
async function moveSelection(project: string): Promise<boolean> {
  if (!canMoveSelection.value) return false;
  const targets = selectedConversations.value.map((c) => ({
    id: c.conversation_id,
    previous: workspace.projectFor(c.conversation_id)?.name,
  }));
  return runBulk(async () => {
    const moved: typeof targets = [];
    try {
      for (const target of targets) {
        if (target.previous !== project) {
          await workspaceApi.moveConversation(target.id, project);
          moved.push(target);
        }
        bulkStatus.value = `${moved.length} of ${targets.length} moved to ${project}`;
      }
    } finally {
      if (moved.length && moved.every((target) => target.previous)) {
        setBulkUndo(
          moved.map((target) => async () => {
            await workspaceApi.moveConversation(target.id, target.previous!);
          }),
          workspace.refresh,
        );
      }
      await workspace.refresh();
    }
    bulkStatus.value = `${moved.length} moved to ${project}`;
  });
}
async function archiveSelection() {
  const restore = showArchived.value;
  const targets = selectedConversations.value.filter((c) => (restore ? c.archived : !c.archived));
  const archived: string[] = [];
  let deletedVM = false;
  let cancelled = false;
  const refresh = async () => {
    if (showArchived.value) await loadArchivedConversations();
    if (searchText.value.trim()) await refreshSearchResults();
  };
  const success = await runBulk(async () => {
    const next = flatVisualOrder.find((c) => !selectionIds.value.has(c.conversation_id)) ?? null;
    try {
      for (const conversation of targets) {
        const id = conversation.conversation_id;
        if (restore) {
          const updated = await api.unarchiveConversation(id);
          archivedConversations.value = [];
          emit("unarchived", updated);
          archived.push(id);
        } else {
          await workspace.refresh();
          if (!workspace.data.value) throw new Error("Workspace has not loaded");
          const deletesVM = !!workspace.archiveNote(id);
          const before = archived.length;
          await workspace.confirmArchive(id, async () => {
            await api.archiveConversation(id);
            archivedConversations.value = [];
            archived.push(id);
            deletedVM ||= deletesVM;
            emit("removed", id, next);
          });
          if (archived.length === before) {
            cancelled = true;
            break;
          }
        }
        bulkStatus.value = `${archived.length} of ${targets.length} ${restore ? "restored" : "archived"}`;
      }
    } finally {
      if (!restore && archived.length && !deletedVM) {
        setBulkUndo(
          archived.map((id) => async () => {
            const updated = await api.unarchiveConversation(id);
            archivedConversations.value = [];
            emit("unarchived", updated);
          }),
          refresh,
        );
      }
      if (archived.length) await refresh();
    }
    bulkStatus.value = cancelled
      ? `${archived.length} of ${targets.length} archived; cancelled`
      : `${archived.length} ${restore ? "restored" : "archived"}`;
  });
  if (success && !cancelled) cancelSelection();
}
const cacheActiveTopLevelRows = computed(
  () =>
    !showArchived.value &&
    !isSearching.value &&
    (groupBy.value === "priority" || groupBy.value === "none" || groupBy.value === "daily"),
);

// The list the tag dropdown describes: whichever list is on screen,
// participant-scoped but unfiltered by tags, so counts match the visible
// participant scope.
const tagFilterPool = computed<ConversationWithParticipants[]>(() => {
  if (isSearching.value)
    return filterConversationsByParticipantQuery(
      filterConversationsByDay(
        filterUnread(searchResults.value ?? []),
        selectedDay.value,
      ),
      selectedUsers.value,
      parsedQuery.value.includeUnattributed,
    );
  const pool = filterUnread(listPool.value);
  return filterConversationsByParticipantQuery(
    filterConversationsByDay(pool, selectedDay.value),
    selectedUsers.value,
    parsedQuery.value.includeUnattributed,
  );
});

// The same on-screen source before participant scoping: the rows the
// participant facet actually decides on (drafts and subagents pass through
// it unconditionally). Identifies when that filter, rather than a text/tag
// miss, caused an empty state, and sizes the user picker's offers.
const participantFilterPool = computed<ConversationWithParticipants[]>(() => {
  const pool = isSearching.value
    ? (searchResults.value ?? [])
    : listPool.value.filter((c) => !c.is_draft);
  return filterConversationsByDay(pool, selectedDay.value);
});

// A dropdown entry. Each carries the whole token it inserts, so the untagged
// entry — `is:untagged`, not a tag — is not a special case in the keyboard
// and click paths.
interface TagOffer {
  tag: string;
  count: number;
  // The token written into the query when this entry is chosen.
  term: string;
  // Rendered without a leading `#`, since it is not a tag.
  untagged?: boolean;
}
const currentOfferedTags = computed<TagOffer[]>(() => {
  const offers: TagOffer[] = offeredTags(tagFilterPool.value, selectedTags.value).map((o) => ({
    tag: o.tag,
    count: o.count,
    term: formatTagTerm(o.tag),
  }));
  // "Untagged" only appears before any tag is chosen: nothing both carries
  // a tag and has none.
  if (selectedTags.value.length === 0 && !parsedQuery.value.untaggedOnly) {
    const count = tagFilterPool.value.filter((c) => parseTags(c).length === 0).length;
    if (count > 0) {
      offers.push({ tag: t("untagged"), count, term: UNTAGGED_TERM, untagged: true });
    }
  }
  return offers;
});
const visibleOfferedTags = computed(() => {
  const typed = activeTagPrefix.value ?? "";
  return rankExactMatchFirst(
    currentOfferedTags.value.filter((o) => tagMatchesQuery(o.tag, typed)),
    (o) => (o.untagged ? "" : o.tag),
    typed,
  );
});

interface UserOffer {
  email: string;
  count: number;
  term: string;
}
const currentOfferedUsers = computed<UserOffer[]>(() => {
  const selected = new Set(selectedUsers.value.map((email) => email.trim().toLowerCase()));
  const candidates = new Map<string, string>();
  const pool = filterDrawerQuery(participantFilterPool.value, parsedQuery.value);
  for (const conversation of pool) {
    for (const participant of conversation.participants ?? []) {
      const email = participant.email.trim();
      const folded = email.toLowerCase();
      if (!folded || selected.has(folded) || candidates.has(folded)) continue;
      candidates.set(folded, email);
    }
  }
  const offers: UserOffer[] = [];
  for (const email of candidates.values()) {
    const count = filterConversationsByParticipantQuery(
      pool,
      [...selectedUsers.value, email],
      false,
    ).length;
    if (count > 0) offers.push({ email, count, term: formatUserTerm(email) });
  }
  return offers.sort((a, b) => b.count - a.count || a.email.localeCompare(b.email));
});
const visibleOfferedUsers = computed(() => {
  const typed = activeUserPrefix.value ?? "";
  const needle = typed.trim().toLowerCase();
  return rankExactMatchFirst(
    currentOfferedUsers.value.filter((offer) => offer.email.toLowerCase().includes(needle)),
    (offer) => offer.email,
    typed,
  );
});
const addUserFilterTooltip = computed(() => ({
  value: "All users added",
  disabled: currentOfferedUsers.value.length > 0,
}));

// A dropdown is open whenever the caret sits in a `tag:` or `user:` term.
// Dismissing it latches until the active term changes.
const filterMenuDismissed = ref(false);
const tagMenuOpen = computed(
  () =>
    searchOpen.value &&
    activeTagPrefix.value !== null &&
    !filterMenuDismissed.value,
);
const userMenuOpen = computed(
  () => searchOpen.value && activeUserPrefix.value !== null && !filterMenuDismissed.value,
);
const filterMenuOpen = computed(() => tagMenuOpen.value || userMenuOpen.value);
watch([activeTagPrefix, activeUserPrefix], () => {
  filterMenuDismissed.value = false;
  highlightIndex.value = 0;
});
function onTagMenuOutside(e: MouseEvent) {
  if (searchWrapRef.value && !searchWrapRef.value.contains(e.target as Node)) {
    filterMenuDismissed.value = true;
  }
}
watch(filterMenuOpen, (open) => {
  if (open) {
    tagMenuConversationSnapshot.value = [...displayedConversations.value];
    document.addEventListener("mousedown", onTagMenuOutside);
  } else {
    tagMenuConversationSnapshot.value = null;
    document.removeEventListener("mousedown", onTagMenuOutside);
  }
});

// True only when the tag filter is what emptied the list, i.e. removing it
// would bring rows back — otherwise a search matching nothing would be
// blamed on the filter.
const emptiedByTagFilter = computed(
  () =>
    queryHasTagFilter(parsedQuery.value) &&
    displayedConversations.value.length === 0 &&
    tagFilterPool.value.length > 0,
);
const emptiedByParticipantFilter = computed(
  () =>
    (selectedUsers.value.length > 0 || parsedQuery.value.includeUnattributed) &&
    displayedConversations.value.length === 0 &&
    filterDrawerQuery(participantFilterPool.value, parsedQuery.value).length > 0,
);

// Keep the keyboard highlight in range as the offered set narrows.
watch(visibleOfferedTags, () => {
  if (highlightIndex.value >= visibleOfferedTags.value.length) highlightIndex.value = 0;
});
watch(visibleOfferedUsers, () => {
  if (highlightIndex.value >= visibleOfferedUsers.value.length) highlightIndex.value = 0;
});

// Completing a middle edit rewrites its exact range. A trailing partial keeps
// the existing behavior of adding a space for the next term.
function chooseTerm(term: string) {
  if (queryEditorRef.value?.completeStructuredTerm(term)) {
    highlightIndex.value = 0;
    return;
  }
  searchQuery.value = completeTermInQuery(searchQuery.value, term);
  highlightIndex.value = 0;
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

function chooseUser(term: string) {
  if (queryEditorRef.value?.completeStructuredTerm(term)) {
    const withoutUnattributed = removeUnattributedFromQuery(searchQuery.value);
    const removedUnattributed = withoutUnattributed !== searchQuery.value;
    searchQuery.value = withoutUnattributed;
    highlightIndex.value = 0;
    if (removedUnattributed) void nextTick(() => queryEditorRef.value?.focusEnd());
    return;
  }
  searchQuery.value = completeTermInQuery(removeUnattributedFromQuery(searchQuery.value), term);
  highlightIndex.value = 0;
  void nextTick(() => queryEditorRef.value?.focusEnd());
}

// Row chips and the filter share one path: both edit the query.
function toggleTagFilter(tag: string) {
  searchQuery.value = toggleTagInQuery(searchQuery.value, tag);
  if (!searchOpen.value) searchOpen.value = true;
}

// Drops the tag terms but keeps the free text, so clearing a filter does not
// also throw away what the user was searching for.
function clearTagFilter() {
  let next = searchQuery.value;
  for (const tag of selectedTags.value) next = removeTagFromQuery(next, tag);
  next = removeUntaggedFromQuery(next);
  searchQuery.value = next.trim() === "" ? "" : next;
}

function clearParticipantFilter() {
  let next = searchQuery.value;
  for (const user of selectedUsers.value) next = removeUserFromQuery(next, user);
  next = removeUnattributedFromQuery(next);
  searchQuery.value = next.trim() === "" ? "" : next;
}

// Null until the workspace loads: the list stays ungrouped meanwhile.
const projectGroups = computed(() => {
  const data = workspace.data.value;
  if (!data) return null;
  const memberships = new Map(data.conversations.map((c) => [c.conversation_id, c.project]));
  const groups = data.projects.map((project) => ({
    id: projectGroupId(project),
    label: project.name,
    project: project as Project | null,
    conversations: [] as Conversation[],
  }));
  const byName = new Map(groups.map((group) => [group.label, group]));
  const noProject = {
    id: NO_PROJECT,
    label: t("noProject"),
    project: null,
    conversations: [] as Conversation[],
  };
  for (const conversation of displayedConversations.value) {
    const project =
      memberships.get(conversation.conversation_id) ??
      props.composerProjects.get(conversation.conversation_id) ??
      (conversation.parent_conversation_id
        ? memberships.get(conversation.parent_conversation_id)
        : undefined);
    const group = project ? byName.get(project) : undefined;
    (group ?? noProject).conversations.push(conversation);
  }
  if (noProject.conversations.length) groups.push(noProject);
  return showArchived.value || searchToolbarActive.value
    ? groups.filter((group) => group.conversations.length)
    : groups;
});

interface Group {
  label: string;
  conversations: ConversationWithState[];
}

const groupedConversations = computed<[string, Group][] | null>(() => {
  if (
    groupBy.value === "priority" ||
    groupBy.value === "none" ||
    groupBy.value === "daily" ||
    groupBy.value === "project" ||
    showArchived.value ||
    isSearching.value
  )
    return null;
  resetOrderRefsForResort();
  void resortKey.value;


  const groups = new Map<string, Group>();
  const ungrouped: ConversationWithState[] = [];
  for (const conv of topLevelConversations.value) {
    let key: string | null = null;
    if (groupBy.value === "cwd") {
      key = conv.cwd || null;
    } else if (groupBy.value === "git_repo") {
      key = conv.git_worktree_root || conv.git_repo_root || null;
    } else if (groupBy.value === "tag") {
      // The key is the whole sorted tag set, so every conversation appears
      // exactly once (a tag-per-group layout would duplicate rows).
      key = tagGroupKey(conv);
    } else if (groupBy.value === "participants") {
      key = participantGroupKey(conv);
    }
    if (!key) {
      ungrouped.push(conv);
      continue;
    }
    let group = groups.get(key);
    if (!group) {
      const label =
        groupBy.value === "tag"
          ? tagGroupLabel(conv)
          : groupBy.value === "participants"
            ? participantGroupLabel(key)
            : formatCwdForDisplay(key) || key;
      group = { label, conversations: [] };
      groups.set(key, group);
    }
    group.conversations.push(conv);
  }

  // Rows within a group keep their own stable order (new arrivals on top,
  // reset by "re-sort"), independent of where they fall in the global list.
  const nextGroupOrder: Record<string, string[]> = {};
  const stableGroupRows = (key: string, rows: ConversationWithState[]) => {
    const { items, order } = applyStableOrder(
      sortConversationsByBucket(rows),
      groupOrder[key] || [],
    );
    nextGroupOrder[key] = order;
    return pinnedFirst(items);
  };
  for (const [key, group] of groups)
    group.conversations = stableGroupRows(key, group.conversations);

  // Tag and participant groups sort alphabetically by their tuple, so a
  // group's position is predictable from its name (participant groups the
  // current user belongs to come first). The recency-ordered modes route
  // through applyStableKeyOrder instead; that pass is skipped here because it
  // pins seen keys to old positions, stranding a new group at the top of an
  // alphabetical list.
  let sorted: [string, Group][];
  if (groupBy.value === "tag") {
    sorted = [...groups.entries()].sort(([a], [b]) => compareTagGroupKeys(a, b));
    groupKeysOrder = sorted.map(([k]) => k);
  } else if (groupBy.value === "participants") {
    sorted = [...groups.entries()].sort(([a], [b]) =>
      compareParticipantGroupKeys(a, b, currentUserEmail),
    );
    groupKeysOrder = sorted.map(([k]) => k);
  } else {
    const allGroups = new Map<string, ConversationWithState[]>();
    for (const conv of stableTopLevelConversations.value) {
      const key =
        groupBy.value === "cwd"
          ? conv.cwd || null
          : conv.git_worktree_root || conv.git_repo_root || null;
      if (!key) continue;
      let group = allGroups.get(key);
      if (!group) {
        group = [];
        allGroups.set(key, group);
      }
      group.push(conv);
    }
    const desiredKeys = [...allGroups.entries()]
      .sort((a, b) => maxBucket(b[1]) - maxBucket(a[1]))
      .map(([k]) => k);
    const stableKeys = applyStableKeyOrder(desiredKeys, groupKeysOrder);
    groupKeysOrder = stableKeys;
    sorted = stableKeys.filter((k) => groups.has(k)).map((k) => [k, groups.get(k)!]);
  }

  if (ungrouped.length > 0) {
    const ungroupedLabel =
      groupBy.value === "tag"
        ? t("untagged")
        : groupBy.value === "participants"
          ? t("unattributed")
          : t("other");
    sorted.push([
      "__ungrouped__",
      { label: ungroupedLabel, conversations: stableGroupRows("__ungrouped__", ungrouped) },
    ]);
  }
  groupOrder = nextGroupOrder;
  return sorted;
});

// The hover title for a truncated group heading: the full label for tag
// groups (their key is NUL-joined, not for eyes), the untruncated path else.
function groupTitle(key: string, group: Group): string | undefined {
  if (key === "__ungrouped__") return undefined;
  return groupBy.value === "tag" || groupBy.value === "participants" ? group.label : key;
}

// Maintain the flat visual order for archive-based next-selection.
watch(
  [
    groupBy,
    projectGroups,
    groupFoldChoices,
    searchFolds,
    searchingProjects,
    groupedConversations,
    displayedConversations,
    collapsedGroups,
  ],
  ([by, projects, , , , grouped, displayed, collapsed]) => {
    flatVisualOrder =
      by === "project" && projects
        ? projects.flatMap((group) => (projectGroupCollapsed(group) ? [] : group.conversations))
        : grouped
          ? grouped.flatMap(([key, group]) => (collapsed.has(key) ? [] : group.conversations))
          : displayed;
  },
  { immediate: true },
);

onUnmounted(() => {
  stopEnhancement();
  searchController?.abort();
  if (searchTimeout) clearTimeout(searchTimeout);
  if (copyTimeout) clearTimeout(copyTimeout);
  document.removeEventListener("mousedown", onGroupMenuOutside);
  document.removeEventListener("mousedown", onTagMenuOutside);
  document.removeEventListener("mousedown", onPendingDeleteOutside);
  document.removeEventListener("mousedown", onTagEditorOutside);
  document.removeEventListener("contextmenu", hideContextMenu);
  window.removeEventListener("shelley-chapters-updated", updateSearchChapters);
});

// Share all row-relevant state + handlers with ConversationDrawerRow via inject.
watch([collapsedGroups, groupFoldChoices, searchFolds], cancelSelection);
watch(selectableIds, (ids) => {
  if (!bulkBusy.value)
    selectionIds.value = new Set([...selectionIds.value].filter((id) => ids.has(id)));
});
provide(DrawerCtxKey, {
  t,
  selectionMode,
  selectionIds,
  selectableIds,
  bulkBusy,
  toggleSelection,
  currentConversationId: computed(() => props.currentConversationId),
  searchText,
  searchQuery,
  searchOpen,
  chapterIndex,
  chapterScores,
  showParticipantBadges: multipleParticipantsAvailable,
  terminalCounts: computed(() => {
    const counts: Record<string, number> = {};
    for (const tm of props.ephemeralTerminals) {
      if (tm.conversationId !== null) {
        counts[tm.conversationId] = (counts[tm.conversationId] ?? 0) + 1;
      }
    }
    return counts;
  }),
  subagentsByParent,
  workingIds,
  expandedSubagents,
  seenIds,
  copiedConvId,
  pendingDeleteId,
  pendingDeleteRef,
  activity: activity.activity,
  activityMark: activity.mark,
  waitDetails: activity.waitDetails,
  activityColumns: activity.judged,
  showAttentionPopovers,

  editingId,
  editingSlug,
  renameInputRef,
  tagEditorId,
  tagInput,
  tagEditorRef,
  tagInputRef,
  draftLabels,
  groupBy,
  rowSize,
  selectedTags,
  selectedUsers,
  toggleTagFilter,
  formatCwdForDisplay,
  workingDirectory,
  handleModifiedClick,
  handleAuxClick,
  selectConversation: (c, question) => emit("select-conversation", c, question),
  toggleSubagents,
  handleStartRename,
  conversationActions,
  openContextMenu,
  contextMenuId,
  handleRename,
  handleRenameKeyDown,
  handleAddTag,
  matchTagOffers,
  handleRemoveTag,
  handleUnarchive,
  handleCopyGitHash,
  handleDeleteClick,
  handleConfirmDelete,
  handleCancelDelete,
});
</script>

<style scoped>
button.drawer-search-shelley {
  border: 1px solid var(--border);
  border-radius: 6px;
  padding: 5px 10px;
  background: var(--bg-secondary);
  color: var(--text-primary);
  font-weight: 500;
}
button.drawer-search-shelley:hover:not(:disabled) {
  border-color: var(--link-color);
  background: var(--bg-base);
}
button.drawer-search-shelley:disabled {
  opacity: 0.5;
}
.drawer-one-line {
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
.nav-tabs {
  display: flex;
  gap: 0.125rem;
  padding: 0.125rem;
  border-radius: 0.5rem;
  background: var(--bg-secondary);
}
.nav-tab {
  padding: 0.125rem 0.625rem;
  border: none;
  border-radius: 0.375rem;
  background: none;
  color: var(--text-secondary);
  font-size: var(--font-size-13);
  font-weight: 500;
  cursor: pointer;
}
.nav-tab.active {
  background: var(--bg-base);
  color: var(--text-primary);
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.1);
}
.priority-tools {
  padding: 0.375rem 0.75rem;
  border-bottom: 1px solid var(--border-color);
}
.priority-tools .nav-tabs .nav-tab {
  display: flex;
  flex: 1;
  align-items: center;
  justify-content: center;
  min-height: 2.125rem;
}
.priority-tools .pi-refresh {
  margin-inline-start: 0.375rem;
  color: var(--text-secondary);
  font-size: 0.7rem;
}
.priority-tools .nav-tab {
  min-height: 1.875rem;
  padding-inline: 0.5rem;
}
.priority-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 0.25rem;
}
.priority-actions .nav-tab {
  padding-inline: 0.25rem;
  font-size: var(--font-size-12);
  white-space: nowrap;
}
.request-filter {
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
  color: var(--text-primary);
}
.priority-tools .nav-tab:not(.active):hover {
  background: var(--bg-hover);
}
.priority-actions .request-filter[aria-pressed="true"] {
  background: var(--text-primary);
  color: var(--bg-base);
}
.priority-list {
  padding-block: 5px 8px;
}
</style>
