import type { InjectionKey, Ref } from "vue";

export const chatGitWorkspaceKey: InjectionKey<Ref<{ path: string; machine: string } | null>> =
  Symbol("chatGitWorkspace");
