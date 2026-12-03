<template>
  <div
    class="resource-notice hook-health-notice"
    :class="{ 'resource-notice-critical': status.critical }"
    :data-testid="`${status.kind}-notice`"
  >
    <span class="resource-notice-icon" aria-hidden="true">!</span>
    <span class="resource-notice-text">
      <!-- Only the title is live: the numbers refresh on every sample and must
           not be re-announced. Keyed so escalating inserts a fresh alert. -->
      <strong
        :key="String(status.critical)"
        :role="status.critical ? 'alert' : 'status'"
        :data-testid="`${status.kind}-notice-title`"
        >{{ t(copy.title[status.critical ? 1 : 0]) }}</strong
      >
      <span class="resource-notice-detail">{{
        t(copy.available).replace("{size}", formatBytes(status.available_bytes))
      }}</span>
      <span v-if="stallPercent" class="resource-notice-detail" :title="t('memoryStalledTitle')"
        >{{ t("memoryStalled").replace("{percent}", String(stallPercent)) }}
        <span class="sr-only">({{ t("memoryStalledTitle") }})</span></span
      >
    </span>
    <a
      v-if="resizeUrl"
      :href="resizeUrl"
      target="_blank"
      rel="noopener noreferrer"
      class="resource-notice-link notice-external"
      :data-testid="`${status.kind}-notice-link`"
      ><span>{{ t("resizeDiskOnExe") }} <NoticeExternalIcon /></span
    ></a>
    <template v-if="status.kind === 'memory'">
      <button
        type="button"
        class="resource-notice-link"
        :aria-label="t('memoryPressureDetails')"
        aria-haspopup="dialog"
        @click="panel?.toggle($event)"
      >
        {{ t("noticeDetails") }}
      </button>
      <Popover ref="panel" :aria-label="t('memoryUsage')">
        <div class="notice-popout">
          <header>
            <strong>{{ t("memoryUsage") }}</strong
            ><button
              type="button"
              class="btn-icon"
              :aria-label="t('closeDetails')"
              @click="panel?.hide()"
            >
              ×
            </button>
          </header>
          <p>
            <strong>{{ formatBytes(status.available_bytes) }}</strong> {{ t("noticeAvailable")
            }}<span v-if="status.total_bytes">
              {{ t("noticeOutOf") }} {{ formatBytes(status.total_bytes) }}</span
            >.
          </p>
          <p v-if="stallPercent">
            {{ t("memoryWaitingDetail").replace("{percent}", String(stallPercent)) }}
          </p>
          <footer>
            <button type="button" class="resource-notice-link" :disabled="busy" @click="act">
              {{ t("investigateWithShelley") }}
            </button>
            <small>{{ t("noticeDraftExplanation") }}</small
            ><small v-if="feedback" role="alert">{{ feedback }}</small>
          </footer>
        </div>
      </Popover>
    </template>
    <button
      type="button"
      class="btn-icon resource-notice-dismiss"
      :aria-label="t('dismiss')"
      :data-testid="`${status.kind}-notice-dismiss`"
      @click="emit('dismiss', status)"
    >
      ×
    </button>
  </div>
</template>

<script setup lang="ts">
// A server-wide low disk space or memory pressure notice, shown once per
// episode until dismissed. Pairs with resource_status on the stream.
import { computed, ref } from "vue";
import Popover from "primevue/popover";
import NoticeExternalIcon from "./NoticeExternalIcon.vue";
import { api } from "../../services/api";
import { navigateToConversationSlug } from "../composables/subagentLive";
import type { ResourceKind, ResourceStatus } from "../../types";
import type { TranslationKeys } from "../../i18n/types";
import { useI18n } from "../composables/i18n";

const props = defineProps<{ status: ResourceStatus }>();
const panel = ref<InstanceType<typeof Popover>>();
const busy = ref(false);
const feedback = ref("");
async function act() {
  busy.value = true;
  feedback.value = "";
  try {
    const draft = await api.createDraft({
      draft: `${formatBytes(props.status.available_bytes)} of memory available. Help me inspect memory usage and identify what is using the most. Start read-only; ask before changing anything.`,
    });
    panel.value?.hide();
    navigateToConversationSlug(encodeURIComponent(draft.conversation_id));
  } catch (error) {
    feedback.value = String(error);
  } finally {
    busy.value = false;
  }
}
const emit = defineEmits<{ dismiss: [status: ResourceStatus] }>();
const { t } = useI18n();

type Key = keyof TranslationKeys;
const COPY: Record<ResourceKind, { title: [Key, Key]; available: Key }> = {
  disk: { title: ["diskSpaceLow", "diskSpaceCritical"], available: "diskSpaceRemaining" },
  memory: {
    title: ["memoryPressureHigh", "memoryPressureCritical"],
    available: "memoryAvailable",
  },
};
const copy = computed(() => COPY[props.status.kind]);

function formatBytes(bytes: number): string {
  if (bytes >= 1e9) return `${(bytes / 1e9).toFixed(1)} GB`;
  return `${Math.round(bytes / 1e6)} MB`;
}

// Zero without PSI, or when memory is short but nothing waits yet.
const stallPercent = computed(() => Math.round(props.status.stall_percent));

// exe.dev VMs grow their disk via the control plane; suggest the current size
// rounded up to the next 10 GB plus 10 GB so the form opens pre-filled.
// Memory has no such link: standalone VMs scale it with vCPUs, and a
// ballooned guest's MemTotal understates the allocation.
const resizeUrl = computed(() => {
  const total = props.status.total_bytes;
  if (props.status.kind !== "disk" || !window.__SHELLEY_INIT__?.is_exe_dev || !total) return null;
  const gb = Math.ceil(total / 1e9 / 10) * 10 + 10;
  const vm = (window.__SHELLEY_INIT__?.hostname ?? "").split(".")[0];
  return `https://exe.dev/suggest?command=${encodeURIComponent(`resize ${vm} --disk=${gb}GB`)}`;
});
</script>
