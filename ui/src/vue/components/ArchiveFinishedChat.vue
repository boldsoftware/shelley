<template>
  <div class="archive-finished">
    <span v-if="pending" role="status">Archived</span>
    <button type="button" @click="pending = !pending">
      <template v-if="pending">Undo</template>
      <template v-else>
        <svg
          viewBox="0 0 20 20"
          width="14"
          height="14"
          fill="none"
          stroke="currentColor"
          stroke-linejoin="round"
          stroke-linecap="round"
          stroke-width="1.5"
          aria-hidden="true"
        >
          <rect x="2" y="3" width="16" height="4" rx="1.2" />
          <path d="M3.5 7v8.5A1.5 1.5 0 0 0 5 17h10a1.5 1.5 0 0 0 1.5-1.5V7M8 10.5h4" />
        </svg>
        Archive chat
      </template>
    </button>
  </div>
</template>

<script setup lang="ts">
const pending = defineModel<boolean>({ required: true });
</script>

<style scoped>
.archive-finished,
button {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  color: var(--text-secondary);
  font-size: var(--font-size-12);
  line-height: 16px;
}
.archive-finished {
  flex: 0 0 auto;
  margin-top: 16px;
  min-height: 30px;
}
.archive-finished::before,
.archive-finished::after {
  content: "";
  height: 1px;
  background: var(--border);
  flex: 1;
}
button {
  background: transparent;
  border: 0;
  border-radius: 6px;
  padding: 6px 10px;
  cursor: pointer;
  font-weight: 400;
}
button:is(:hover, :focus-visible) {
  color: var(--text-primary);
  background: var(--bg-hover);
}

@media (pointer: coarse) {
  button,
  .archive-finished {
    min-height: 44px;
  }
}
</style>
