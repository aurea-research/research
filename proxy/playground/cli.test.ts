import { expect, test } from "bun:test";
import { chromium } from "playwright";
import { ask } from "./cli";

test("waits for the composer, enables tools and returns the final generation", async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH || Bun.which("chromium") || undefined });
  try {
    const page = await browser.newPage();
    const url = "https://buildapi.ngc.nvidia.com/v2/predict/example";
    const submitted: { prompt: string; tools: boolean }[] = [];
    await page.route(url, async route => {
      submitted.push(route.request().postDataJSON());
      const choice = submitted.length === 1
        ? { finish_reason: "tool_calls", delta: {} }
        : { finish_reason: "stop", delta: { content: "Azul" } };
      await route.fulfill({
        contentType: "text/event-stream",
        body: 'data: ' + JSON.stringify({ choices: [choice] }) + '\n\ndata: [DONE]\n\n',
      });
    });
    await page.setContent(`
      <textarea aria-label="chat prompt"></textarea>
      <button aria-label="Send" disabled>Send</button>
      <dialog id="tools-side-panel">
        <label><input type="checkbox" role="switch">Activate All Tools</label>
        <form method="dialog"><button>Close Side Panel</button></form>
      </dialog>
      <script>
        const field = document.querySelector("textarea");
        const send = document.querySelector("button");
        const panel = document.querySelector("dialog");
        setTimeout(() => {
          field.oninput = () => { send.disabled = !field.value.trim(); };
          const tools = document.createElement("button");
          tools.setAttribute("aria-controls", panel.id);
          tools.textContent = "Tools";
          tools.onclick = () => panel.showModal();
          document.body.append(tools);
        }, 200);
        send.onclick = async () => {
          const payload = { prompt: field.value, tools: panel.querySelector("input").checked };
          const submit = () => fetch(${JSON.stringify(url)}, {
            method: "POST", body: JSON.stringify(payload),
          });
          await (await submit()).text();
          await submit();
        };
      </script>`);
    expect(await ask(page, "Qual é a cor?\nResponda em português.", false, true, false)).toBe("Azul");
    expect(submitted).toEqual(Array(2).fill({ prompt: "Qual é a cor?\nResponda em português.", tools: true }));
  } finally {
    await browser.close();
  }
}, 15_000);
