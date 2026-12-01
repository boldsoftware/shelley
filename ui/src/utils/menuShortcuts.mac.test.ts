import { strict as assert } from "node:assert";

const navigatorDescriptor = Object.getOwnPropertyDescriptor(globalThis, "navigator");
Object.defineProperty(globalThis, "navigator", {
  configurable: true,
  value: { platform: "MacIntel" },
});

function ev(part: Partial<KeyboardEvent>): KeyboardEvent {
  return {
    code: "BracketLeft",
    key: "`",
    ctrlKey: true,
    metaKey: false,
    shiftKey: true,
    altKey: false,
    ...part,
  } as KeyboardEvent;
}

try {
  const { isMac, matchChatInterfaceAction, menuShortcutLabel, menuShortcutAriaKeys } =
    await import("./menuShortcuts");
  assert.equal(isMac, true);
  assert.equal(matchChatInterfaceAction(ev({})), "terminal", "Control+Shift+@ on Mac JIS");
  assert.equal(
    matchChatInterfaceAction(ev({ code: "Backquote", shiftKey: false })),
    "terminal",
    "original Control+backtick binding",
  );
  assert.equal(matchChatInterfaceAction(ev({ ctrlKey: false })), null, "typing backtick");
  assert.equal(
    matchChatInterfaceAction(ev({ ctrlKey: false, metaKey: true })),
    null,
    "Command is not Control",
  );
  assert.equal(matchChatInterfaceAction(ev({ metaKey: true })), null, "extra Command");
  assert.equal(matchChatInterfaceAction(ev({ altKey: true })), null, "extra Option");
  assert.equal(
    matchChatInterfaceAction(ev({ key: "@", shiftKey: false })),
    null,
    "Control+@ without Shift",
  );
  assert.equal(
    matchChatInterfaceAction(ev({ key: "{" })),
    null,
    "Control+Shift+[ on a US layout is not the JIS alias",
  );
  assert.equal(
    matchChatInterfaceAction(ev({ code: "KeyD", key: "D", ctrlKey: false, metaKey: true })),
    "diffs",
    "other Mac menu shortcuts are unchanged",
  );
  assert.equal(
    matchChatInterfaceAction(
      ev({ code: "KeyY", key: "Y", ctrlKey: false, metaKey: true, shiftKey: true }),
    ),
    "brevity",
    "Command+Shift+Y toggles brevity on a Mac",
  );
  assert.equal(
    matchChatInterfaceAction(
      ev({ code: "KeyY", key: "Y", ctrlKey: true, metaKey: false, shiftKey: true }),
    ),
    null,
    "Control+Shift+Y does not, since Command is the Mac modifier",
  );
  assert.equal(
    matchChatInterfaceAction(
      ev({ code: "KeyY", key: "Y", ctrlKey: false, metaKey: true, shiftKey: false }),
    ),
    null,
    "Command+Y without Shift is not brevity",
  );
  assert.equal(menuShortcutLabel("terminal"), "⌃` / ⌃⇧@ (JIS)");
  assert.equal(menuShortcutLabel("diffs"), "⌘⇧D");
  assert.equal(menuShortcutAriaKeys("brevity"), "Meta+Shift+Y", "Command is Meta to ARIA");
  assert.equal(menuShortcutAriaKeys("terminal"), "Control+`", "Control stays Control");
  console.log("✓ menuShortcuts.mac: 17 assertions passed");
} finally {
  if (navigatorDescriptor) {
    Object.defineProperty(globalThis, "navigator", navigatorDescriptor);
  } else {
    Reflect.deleteProperty(globalThis, "navigator");
  }
}
