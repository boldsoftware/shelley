// Reactive conversation visibility setting shared by the menu and chat renderer.
// Conversations with the message_user tool keep a separate setting: their
// choices are "all" and "brief" (the chat only), and they default to brief.
import { computed, ref, type Ref } from "vue";
import {
  getConversationViewMode,
  getMessageUserViewMode,
  setConversationViewMode as persist,
  setMessageUserViewMode as persistMessageUser,
  type ConversationViewMode,
  type MessageUserViewMode,
} from "../../services/settings";

const mode = ref(getConversationViewMode());
const messageUserMode = ref<MessageUserViewMode>(getMessageUserViewMode());

/** messageUser: whether the open conversation has the message_user tool. */
export function useConversationView(messageUser: Ref<boolean>) {
  const conversationViewMode = computed<ConversationViewMode>(() =>
    messageUser.value ? messageUserMode.value : mode.value,
  );
  // What the Brevity toggle switches to: this conversation's trimmed-down view
  // when everything is showing, "all" otherwise.
  const nextViewMode = computed<ConversationViewMode>(() =>
    conversationViewMode.value !== "all" ? "all" : messageUser.value ? "brief" : "end-of-turn",
  );
  function setConversationViewMode(next: ConversationViewMode) {
    if (messageUser.value) {
      if (next === "end-of-turn") return;
      persistMessageUser(next);
      messageUserMode.value = next;
    } else {
      if (next === "brief") return;
      persist(next);
      mode.value = next;
    }
  }
  return {
    conversationViewMode,
    nextViewMode,
    setConversationViewMode,
    toggleConversationViewMode() {
      setConversationViewMode(nextViewMode.value);
    },
  };
}

export type { ConversationViewMode };
