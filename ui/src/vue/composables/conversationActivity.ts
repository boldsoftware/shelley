import { computed } from "vue";
import type { ConversationWithState } from "../../types";
import {
  activityMark,
  conversationActivities,
  workingConversationIds,
} from "../../utils/workingConversations";
import { useFeatureFlag } from "./featureFlags";

/** Whether the UI takes the server's verdict on whose move a conversation is. */
export const useJudged = () => useFeatureFlag("awaiting-user-ui");

/** What the listed conversations are doing: see utils/workingConversations. */
export function useConversationActivity(conversations: () => ConversationWithState[]) {
  const judged = useJudged();
  const workingIds = computed(() => workingConversationIds(conversations()));
  const activities = computed(() =>
    conversationActivities(conversations(), workingIds.value, judged.value),
  );
  const activity = (id: string) => activities.value(id);
  const mark = (id: string) => activityMark(activity(id), judged.value);
  return { judged, workingIds, activity, mark };
}
