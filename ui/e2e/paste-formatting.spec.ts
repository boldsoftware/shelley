import { expect, test } from "@playwright/test";

test("pasting rich text keeps bullets and numbering as Markdown", async ({ page }) => {
  await page.goto("/new");
  const input = page.getByTestId("message-input");
  await input.fill("Notes: ");
  await input.evaluate((textarea) => {
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/plain", "one\ntwo\nfirst\nsecond");
    clipboardData.setData(
      "text/html",
      "<ul><li>one</li><li>two<ol><li>first</li><li>second</li></ol></li></ul>",
    );
    textarea.dispatchEvent(
      new ClipboardEvent("paste", { clipboardData, bubbles: true, cancelable: true }),
    );
  });
  await expect(input).toHaveValue("Notes: - one\n- two\n  1. first\n  2. second");
  await expect(page.getByTestId("send-button")).toBeEnabled();
});
