<template>
  <div class="form-group">
    <label>Provider</label>
    <div class="provider-buttons" role="group" aria-label="Provider">
      <button v-for="option in directProviders" :key="option.value" type="button"
        :class="['provider-btn', { selected: !chatgptSelected && selected === option.value }]"
        :aria-pressed="!chatgptSelected && selected === option.value"
        @click="selectDirect(option.value)">{{ option.label }}</button>
      <button v-if="chatgpt" type="button"
        :class="['provider-btn', 'provider-btn-chatgpt', { selected: chatgptSelected }]"
        :aria-pressed="chatgptSelected" data-testid="provider-chatgpt" @click="emit('chatgpt')">
        <ChatGPTLogo :size="14" /><span>ChatGPT</span>
      </button>
      <button type="button" :class="['provider-btn', { selected: !chatgptSelected && selected === 'other' }]"
        :aria-pressed="!chatgptSelected && selected === 'other'" @click="selectOther">Other…</button>
    </div>
  </div>
  <template v-if="!chatgptSelected">
    <template v-if="selected === 'other'">
      <div class="form-group">
        <label :for="`${inputId}-provider`">Provider</label>
        <select :id="`${inputId}-provider`" :value="preset" @change="selectPreset(($event.target as HTMLSelectElement).value)">
          <option value="choose" disabled>Choose a provider…</option>
          <option v-for="item in otherPresets" :key="item.url" :value="item.url">{{ item.name }}</option>
          <option value="">Custom URL</option>
        </select>
      </div>
    </template>

    <div v-if="selected === 'other' && preset === ''" class="form-group">
      <label :for="inputId">{{ t('endpoint') }}</label>
      <InputText :id="inputId" :data-testid="inputId" :model-value="endpoint" type="text" inputmode="url"
        :placeholder="t('endpoint')" :dt="inputFieldDt" autocomplete="off" autocapitalize="none"
        autocorrect="off" :spellcheck="false" fluid @update:model-value="emit('update:endpoint', $event ?? '')" />
    </div>
    <div v-if="((selected === 'other' && preset !== 'choose') || selected === 'gemini') && (availableFormats.length > 1 || !availableFormats.includes(providerType))" class="form-group">
      <label :for="`${inputId}-format`">API format</label>
      <select :id="`${inputId}-format`" :value="providerType" @change="emit('update:providerType', ($event.target as HTMLSelectElement).value as ProviderType)">
        <option v-if="!availableFormats.includes(providerType)" :value="providerType" disabled>{{ PROVIDER_LABELS[providerType] }}</option>
        <option v-for="format in availableFormats" :key="format" :value="format">{{ PROVIDER_LABELS[format] }}</option>
      </select>
    </div>
  </template>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import InputText from "primevue/inputtext";
import ChatGPTLogo from "./ChatGPTLogo.vue";
import { inputFieldDt } from "./configFieldDt";
import { useI18n } from "../composables/i18n";
import { DEFAULT_ENDPOINTS, ENDPOINT_PRESETS, PROVIDER_LABELS, providerTypes, type ProviderType } from "./customModelConstants";

const props = defineProps<{ providerType: ProviderType; endpoint: string; inputId: string; connection?: boolean; chatgpt?: boolean; chatgptSelected?: boolean }>();
const emit = defineEmits<{ (e: "update:providerType", value: ProviderType): void; (e: "update:endpoint", value: string): void; (e: "chatgpt"): void; (e: "api"): void }>();
const { t } = useI18n();
const directProviders = [
  { value: "anthropic", label: "Anthropic" },
  { value: "openai-responses", label: "OpenAI" },
  { value: "gemini", label: "Gemini" },
] as const;
type DirectProvider = typeof directProviders[number]["value"];
const otherPresets = ENDPOINT_PRESETS.openai.filter((item) => item.name !== "OpenAI");
function directEndpoint(type: DirectProvider) {
  return props.connection && type === "anthropic" ? DEFAULT_ENDPOINTS.anthropic.replace(/\/messages$/, "") : DEFAULT_ENDPOINTS[type];
}
const direct = directProviders.find((item) => (item.value === props.providerType || (item.value === "gemini" && props.providerType === "gemini-interactions")) && directEndpoint(item.value) === props.endpoint);
const selected = ref<DirectProvider | "other">(direct?.value ?? "other");
const preset = ref(otherPresets.find((item) => item.url === props.endpoint)?.url ?? "");
const availableFormats = computed(() => {
  if (selected.value === "gemini") return providerTypes.filter((type) => type === "gemini" || type === "gemini-interactions");
  if (!preset.value) return providerTypes;
  return providerTypes.filter((type) => ENDPOINT_PRESETS[type].some((item) => item.url === preset.value));
});
function selectDirect(type: DirectProvider) {
  emit("api");
  if (selected.value === type) return;
  selected.value = type;
  emit("update:providerType", type);
  emit("update:endpoint", directEndpoint(type));
}
function selectOther() {
  emit("api");
  if (selected.value === "other") return;
  selected.value = "other";
  preset.value = "choose";
  emit("update:providerType", "openai");
  emit("update:endpoint", "");
}
function selectPreset(url: string) {
  preset.value = url;
  emit("update:endpoint", url);
  if (url && !availableFormats.value.includes(props.providerType)) emit("update:providerType", availableFormats.value[0]);
}

</script>
