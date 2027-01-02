<template>
  <div v-if="!pending || pending !== bulkDismissal" class="waiting-on-you">
    <div v-if="pending" class="dismissed" role="status">
      Request dismissed
      <button v-if="!pending.saving" type="button" class="undo-request" @click.stop="pending.undo">
        Undo
      </button>
    </div>
    <div v-else class="status">
      <span role="status">Waiting on you</span>
      <button
        type="button"
        aria-label="Dismiss request without replying"
        title="Dismiss request without replying"
        @click.stop="dismissInput(row)"
      >
        <span aria-hidden="true">×</span>
        <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true">
          <path d="M3 3l8 8M11 3l-8 8" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
        </svg>
      </button>
    </div>
    <span v-if="dismissalError" role="alert" class="error-line">{{ dismissalError }}</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from "vue";
import type { InputRequest } from "../composables/inputDismissals";
import { bulkDismissal, dismissalError, dismissInput, pendingDismissal } from "../composables/inputDismissals";

const props = defineProps<{ row: InputRequest }>();
const pending = computed(() => pendingDismissal(props.row));
</script>

<style scoped>
:global(.lit-reply) {
  --lit-badge: #eff1f4;
  background: white;
  box-shadow: inset 0 0 0 1px #e2e4e8;
  border-radius: 0.5rem;
  margin: 0.375rem -0.75rem;
  padding: 0.625rem 0.75rem;
}
:global(.dark .lit-reply) {
  --lit-badge: color-mix(in srgb, #4a566a 85%, #273142);
  background: #273142;
  box-shadow: none;
}
:global(.lit-reply > .message-action-bar-wrapper) {
  top: calc(22px + 0.625rem);
  transform: translateY(calc(-30px - 0.625rem));
}
.waiting-on-you {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  margin-top: 0.5rem;
  gap: 0.25rem;
}
.status {
  display: flex;
  align-items: center;
  padding-inline-start: 0.5rem;
  border-radius: 5px;
  background: var(--lit-badge);
  color: #4b5563;
  font-size: var(--font-size-11);
  line-height: 0.875rem;
  font-weight: 400;
  white-space: nowrap;
}
.dark .status {
  color: white;
}
.dismissed {
  display: flex;
  align-items: center;
  gap: 0.375rem;
  font-size: var(--font-size-12);
  color: var(--text-secondary);
}
.undo-request {
  width: auto;
  color: var(--color-blue, #2563eb);
  font-size: inherit;
  text-decoration: underline;
  text-underline-offset: 3px;
}
.status::before {
  content: "";
  width: 6px;
  height: 6px;
  border-radius: 50%;
  margin-inline-end: 6px;
  background: white;
}
:root:not(.dark) .status::before {
  box-shadow: 0 0 0 1px #929ca9;
}
:root:not(.dark) button svg,
.dark button span {
  display: none;
}
button {
  position: relative;
  display: grid;
  place-items: center;
  margin-inline-start: 3px;
  width: 24px;
  height: 24px;
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: var(--font-size-13);
  letter-spacing: inherit;
  border: none;
  border-radius: 4px;
  padding: 0;
  cursor: pointer;
}
button:is(:hover, :focus-visible) {
  background: #1118270e;
  color: #111827;
}
.dark button:is(:hover, :focus-visible) {
  background: rgb(255 255 255 / 16%);
  color: white;
}
@media (pointer: coarse) {
  button::before {
    content: "";
    position: absolute;
    inset: -10px;
  }
}
</style>
