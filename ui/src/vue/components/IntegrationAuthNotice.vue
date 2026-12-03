<template>
  <div v-if="visible" class="resource-notice hook-health-notice">
    <span class="resource-notice-icon" aria-hidden="true">!</span>
    <strong class="resource-notice-text" role="status">{{ t("integrationSignIn").replace("{servers}", issue) }}</strong>
    <a class="resource-notice-link notice-external" href="https://exe.dev/integrations" target="_blank" rel="noopener noreferrer" @click="retryAfterVisit">
      <span>{{ t("integrationManageSignIn") }} <NoticeExternalIcon /></span>
    </a>
    <button type="button" class="btn-icon resource-notice-dismiss" :aria-label="t('dismiss')" @click="dismiss">×</button>
  </div>
</template>

<script setup lang="ts">
import { useIntegrationAuth } from "../composables/integrationAuth";
import NoticeExternalIcon from "./NoticeExternalIcon.vue";
import { useI18n } from "../composables/i18n";

const { t } = useI18n();
const { issue, visible, dismiss, retryAfterVisit } = useIntegrationAuth();
</script>
