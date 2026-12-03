<template>
  <div class="resource-notice hook-health-notice" data-testid="hook-health-notice">
    <span class="resource-notice-icon" aria-hidden="true">!</span>
    <span class="resource-notice-text">
      <strong role="status" data-testid="hook-health-title">{{
        t("hookFailureTitle").replace("{hook}", "end-of-turn")
      }}</strong>
    </span>
    <button
      type="button"
      class="resource-notice-link"
      aria-haspopup="dialog"
      @click="panel?.toggle($event)"
    >
      {{ t("noticeDetails") }}
    </button>
    <Popover ref="panel" :aria-label="t('hookFailureDetails')">
      <div class="hook-panel notice-popout">
        <header>
          <strong>{{ t("endOfTurnHook") }}</strong
          ><button
            type="button"
            class="btn-icon"
            :aria-label="t('closeDetails')"
            @click="panel?.hide()"
          >
            ×
          </button>
        </header>
        <p>{{ t("hookFollowupFailed") }}</p>
        <dl>
          <dt>{{ t("hookFile") }}</dt>
          <dd><code>end-of-turn</code></dd>
          <dt>{{ t("consecutiveFailures") }}</dt>
          <dd>{{ status.failures }}</dd>
          <template v-if="status.last_failure_at"
            ><dt>{{ t("lastFailure") }}</dt>
            <dd>
              <time :datetime="status.last_failure_at">{{
                new Date(status.last_failure_at).toLocaleString()
              }}</time>
            </dd></template
          >
          <template v-if="status.conversation_id"
            ><dt>{{ t("affectedChat") }}</dt>
            <dd>
              <a :href="`/c/${encodeURIComponent(status.conversation_id)}`">{{
                status.conversation_id
              }}</a>
            </dd></template
          >
        </dl>
        <footer>
          <button
            type="button"
            class="resource-notice-link"
            data-testid="hook-health-troubleshoot"
            :disabled="busy"
            @click="emit('troubleshoot', status)"
          >
            {{ t("troubleshootHookNewChat") }}
          </button>
          <small>{{ t("hookTroubleshootExplanation") }}</small>
        </footer>
      </div>
    </Popover>
    <button
      type="button"
      class="btn-icon resource-notice-dismiss"
      :aria-label="t('dismiss')"
      data-testid="hook-health-dismiss"
      :disabled="busy"
      @click="emit('dismiss', status)"
    >
      ×
    </button>
  </div>
</template>

<script setup lang="ts">
import { ref } from "vue";
import Popover from "primevue/popover";
import type { HookHealthStatus } from "../../types";
import { useI18n } from "../composables/i18n";

defineProps<{ status: HookHealthStatus; busy: boolean }>();
const emit = defineEmits<{
  dismiss: [status: HookHealthStatus];
  troubleshoot: [status: HookHealthStatus];
}>();
const { t } = useI18n();
const panel = ref<InstanceType<typeof Popover>>();
</script>

<style scoped>
.hook-panel p {
  font-size: 0.85rem;
  margin: 0.6rem 0;
}
.hook-panel dl {
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 0.45rem 1rem;
  margin-bottom: 0;
  padding: 0.75rem 0;
  border-top: 1px solid #8884;
}
.hook-panel dt,
.hook-panel small {
  opacity: 0.75;
}
.hook-panel dd {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
