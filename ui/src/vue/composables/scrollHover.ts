import { ref } from "vue";

// Content scrolling under a still pointer makes the browser move hover from
// row to row, mounting and unmounting each message's action bar on the way.
// Hover waits for the pointer itself to move (or press) after a scroll.
export const hoverSuspended = ref(false);

if (typeof window !== "undefined") {
  const options = { capture: true, passive: true };
  window.addEventListener("scroll", () => (hoverSuspended.value = true), options);
  window.addEventListener(
    "mousemove",
    (e) => {
      if (e.movementX || e.movementY) hoverSuspended.value = false;
    },
    options,
  );
  window.addEventListener("pointerdown", () => (hoverSuspended.value = false), options);
}
