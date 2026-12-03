import { computed, ref } from "vue";
import { mcpServersApi, type McpServer } from "../../services/api";

type AuthApi = {
  list: (signal: AbortSignal) => Promise<McpServer[]>;
  tools: (name: string, signal: AbortSignal) => Promise<unknown>;
};

export function createIntegrationAuthChecker(api: AuthApi) {
  const failed = ref<string[]>([]);
  let started = false;
  async function check(names: string[], retainOnError: boolean) {
    const results = await Promise.all(
      names.map(async (name) => {
        try {
          await api.tools(name, AbortSignal.timeout(8000));
          return "";
        } catch (error) {
          if (error instanceof Error && error.message.includes("needs authentication")) return name;
          return retainOnError ? name : "";
        }
      }),
    );
    failed.value = results.filter(Boolean).sort();
  }
  async function start() {
    if (started) return;
    started = true;
    try {
      const servers = await api.list(AbortSignal.timeout(8000));
      await check(
        servers.filter((s) => s.integration).map((s) => s.name),
        false,
      );
    } catch {
      // A discovery failure is not evidence of missing credentials.
    }
  }
  async function retry() {
    if (failed.value.length) await check([...failed.value], true);
  }
  return { failed, start, retry };
}

const checker = createIntegrationAuthChecker(mcpServersApi);
const dismissed = ref(
  typeof sessionStorage === "undefined"
    ? ""
    : (sessionStorage.getItem("integration-auth-dismissed") ?? ""),
);
const issue = computed(() => checker.failed.value.join(", "));
export const visibleIntegrationAuth = computed(
  () => issue.value !== "" && issue.value !== dismissed.value,
);

export function useIntegrationAuth() {
  void checker.start();
  function dismiss() {
    dismissed.value = issue.value;
    sessionStorage.setItem("integration-auth-dismissed", dismissed.value);
  }
  function retryAfterVisit() {
    window.addEventListener(
      "focus",
      () => {
        void checker.retry().then(() => {
          if (!issue.value) {
            dismissed.value = "";
            sessionStorage.removeItem("integration-auth-dismissed");
          }
        });
      },
      { once: true },
    );
  }
  return { issue, visible: visibleIntegrationAuth, dismiss, retryAfterVisit };
}

export function handledIntegrationAuthWarning(warning: string): boolean {
  return isHandledAuthWarning(warning, checker.failed.value, visibleIntegrationAuth.value);
}

export function isHandledAuthWarning(warning: string, names: string[], visible: boolean): boolean {
  return (
    visible &&
    names.some(
      (name) => warning.startsWith(`${name}: `) && warning.includes("needs authentication"),
    )
  );
}
