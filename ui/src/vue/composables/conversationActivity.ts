import { computed, type ComputedRef, type InjectionKey } from "vue";
import type { ConversationWithState } from "../../types";
import {
  activityMark,
  conversationActivities,
  workingConversationIds,
} from "../../utils/workingConversations";
import { useFeatureFlag } from "./featureFlags";
import { pendingDismissal, type InputRequest } from "./inputDismissals";

/** Whether the UI takes the server's verdict on whose move a conversation is. */
export const useJudged = () => useFeatureFlag("awaiting-user-ui");

export const inputRequestKey: InjectionKey<
  ComputedRef<{
    row: InputRequest;
    dismissed: boolean;
  } | null>
> = Symbol("input-request");

/** What the listed conversations are doing: see utils/workingConversations. */
export function useConversationActivity(conversations: () => ConversationWithState[]) {
  const judged = useJudged();
  const workingIds = computed(() => workingConversationIds(conversations()));
  const activities = computed(() =>
    conversationActivities(conversations(), workingIds.value, judged.value),
  );
  const activity = (id: string) => activities.value(id);
  const listed = computed(() => new Map(conversations().map((c) => [c.conversation_id, c])));
  const waitDetails = (id: string) => {
    const c = listed.value.get(id);
    return judged.value && c && !c.working && !c.archived && c.awaiting
      ? c.wait_details
      : undefined;
  };
  const input = (id: string) => {
    const details = waitDetails(id);
    const c = listed.value.get(id);
    if (
      c &&
      details?.input_kind &&
      details.input_action &&
      details.input_sequence_id &&
      (!details.input_dismissed || pendingDismissal(c))
    )
      return c;
  };
  const request = (id: string) => {
    const c = input(id);
    if (c && !pendingDismissal(c)) return c;
  };
  const finished = (id: string) => {
    const c = listed.value.get(id);
    const details = waitDetails(id);
    return (
      c?.awaiting === "user" &&
      details?.archive_reason &&
      !details.input_kind &&
      !details.input_action &&
      !details.waiting_on?.length &&
      !c.is_draft &&
      !c.draft &&
      !c.turn_interrupted &&
      !c.parent_conversation_id &&
      !c.subagents_working &&
      !workingIds.value.has(id)
    );
  };
  // A dependency can bring the agent back even when the user can act now.
  const progress = (id: string) => (waitDetails(id)?.waiting_on?.length ? "work" : activity(id));
  const mark = (id: string) =>
    request(id) ? ("input" as const) : activityMark(progress(id), judged.value);
  return { judged, workingIds, activity, progress, mark, waitDetails, input, request, finished };
}
