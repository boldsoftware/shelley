<!-- A commit identity's name and email, offering the exe.dev account's
     email; with prefill, empty fields take it once it loads. -->
<template>
  <div class="project-action-fields">
    <div>
      <label :for="`${id}-name`">{{ t("commitIdentityName") }}</label>
      <input
        :id="`${id}-name`"
        :value="modelValue.name"
        :list="`${id}-names`"
        :placeholder="placeholder?.name"
        :required="required || !!modelValue.email.trim()"
        :disabled="disabled"
        maxlength="254"
        autocomplete="off"
        data-testid="commit-identity-name"
        @input="update('name', $event)"
      />
      <datalist :id="`${id}-names`">
        <option v-for="name in suggestions?.names ?? []" :key="name" :value="name" />
      </datalist>
    </div>
    <div>
      <label :for="`${id}-email`">{{ t("commitIdentityEmail") }}</label>
      <input
        :id="`${id}-email`"
        :value="modelValue.email"
        type="email"
        :list="`${id}-emails`"
        :placeholder="placeholder?.email"
        :required="required || !!modelValue.name.trim()"
        :disabled="disabled"
        maxlength="254"
        autocomplete="off"
        data-testid="commit-identity-email"
        @input="update('email', $event)"
      />
      <datalist :id="`${id}-emails`">
        <option
          v-for="email in suggestions?.emails ?? []"
          :key="email.email"
          :value="email.email"
          :label="`${email.email} (${t(SOURCE_LABELS[email.source])})`"
        />
      </datalist>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, useId, watch } from "vue";
import {
  workspaceApi,
  type CommitIdentity,
  type CommitIdentitySuggestions,
} from "../../services/workspace";
import { useI18n } from "../composables/i18n";
import { prefillCommitIdentity } from "../../utils/commitIdentity";
import type { TranslationKeys } from "../../i18n/types";

const props = defineProps<{
  modelValue: CommitIdentity;
  prefill?: boolean;
  required?: boolean;
  placeholder?: CommitIdentity;
  disabled?: boolean;
}>();
const emit = defineEmits<{ (e: "update:modelValue", identity: CommitIdentity): void }>();
const { t } = useI18n();
const id = useId();
const SOURCE_LABELS: Record<
  CommitIdentitySuggestions["emails"][number]["source"],
  keyof TranslationKeys
> = {
  exe_dev: "commitEmailExeDev",
};
// Suggestions are offers: failing to load them leaves the fields to type in.
const suggestions = ref<CommitIdentitySuggestions | null>(null);

function update(field: keyof CommitIdentity, event: Event) {
  emit("update:modelValue", {
    ...props.modelValue,
    [field]: (event.target as HTMLInputElement).value,
  });
}
void workspaceApi
  .commitIdentitySuggestions()
  .then((result) => (suggestions.value = result))
  .catch(() => {});
watch(
  () => [props.prefill, suggestions.value] as const,
  ([prefill, loaded]) => {
    if (!prefill || !loaded) return;
    const filled = prefillCommitIdentity(props.modelValue, loaded);
    if (filled.name !== props.modelValue.name || filled.email !== props.modelValue.email)
      emit("update:modelValue", filled);
  },
  { immediate: true },
);
</script>
