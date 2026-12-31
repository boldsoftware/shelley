<template>
  <article :class="{ standalone: standalone && tree.files && tree.head }" :title="tree.gitRoot">
    <h3 v-if="tree.subject && (standalone || (latest && tree.anchor && !tree.tipAncestor))" class="tip-subject">{{ tree.subject }}</h3>
    <div class="branch-tip" :class="{ upstream: tree.atRef }">
      <div><span v-if="latest" class="now">Now</span><strong>{{ tree.branch === '(detached)' ? 'Detached HEAD' : tree.branch }}</strong></div>
      <button v-if="tree.head" type="button" :aria-label="`Diff for tip ${tree.head.slice(0, 8)}`" :title="tree.subject"
        @click="emit('diff')">
        {{ tree.atRef }} <code>{{ tree.head.slice(0, 8) }}</code>
      </button>
      <span v-else>No commits yet</span>
    </div>
    <div class="state">
      <small v-if="latest || tree.worktree">{{ label }}</small>
      <button v-if="tree.files" type="button" class="pending" @click="emit('working')">
        {{ tree.files }} uncommitted {{ tree.files === 1 ? 'file' : 'files' }} ›
      </button>
      <span v-else-if="latest || standalone">Clean</span>
    </div>
    <p v-if="status" class="tip-status">{{ status }}</p>
    <p v-if="tree.comparison" class="comparison">
      <template v-if="!tree.comparison.added && !tree.comparison.removed">Tracked files match</template>
      <template v-else-if="tree.comparison.file && tree.comparison.added === 1 && tree.comparison.removed === 1">One line differs from</template>
      <template v-else>+{{ tree.comparison.added }} −{{ tree.comparison.removed }} compared with</template>
      {{ ' ' }}<code>{{ tree.comparison.oid.slice(0, 8) }}</code><span v-if="tree.comparison.file">&nbsp;· {{ tree.comparison.file }}</span>
    </p>
    <details v-if="tree.historyNotice && status"><summary>History limits</summary>{{ tree.historyNotice }}</details>
    <p v-else-if="tree.historyNotice" class="history-notice">{{ tree.historyNotice }}</p>
    <span v-if="tree.samePatch" class="tip-status">Same patch as <code>{{ tree.anchor?.slice(0, 8) }}</code> after rebase</span>
    <span v-if="tree.tipAncestor" class="tip-status">{{ (tree.tipGap ?? 0) + 1 }} {{ tree.tipGap ? 'commits' : 'commit' }} after <code>{{ tree.tipAncestor.slice(0, 8) }}</code> from this chat</span>
    <span v-if="tree.rebased" class="tip-status">Branch rebased since this chat’s commit</span>
  </article>
</template>

<script setup lang="ts">
import type { GraphCommit } from "./chatGraphLanes";

export type WorkingTree = { comparison?: { oid: string; added: number; removed: number; file?: string }; workspaceOnly?: boolean; historyNotice?: string; amendments?: GraphCommit[]; rebased?: boolean; samePatch?: boolean; graphRoot?: string; anchor?: string; gitRoot: string; worktree?: boolean; branch: string; head: string; tipAncestor?: string; tipGap?: number; files: number; atRef?: string; subject?: string };
defineProps<{ tree: WorkingTree; label: string; latest?: boolean; status?: string; standalone?: boolean }>();
const emit = defineEmits<{ diff: []; working: [] }>();
</script>
