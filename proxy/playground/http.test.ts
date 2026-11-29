import { expect, test } from "bun:test";
import type { BrowserContext } from "playwright";
import { createHandler } from "./http";

test("preserves custom tools and translates a Claude tool round trip", async () => {
  const model = "minimaxai/minimax-m3.1-flash";
  const schema = { type: "object", properties: { label: { type: "string" } } };
  const definition = { name: "lookup_number", input_schema: schema };
  const customTool = { type: "function", function: { name: "lookup_number", parameters: schema } };
  const conversation = [{ role: "user", content: "Look up azul." }];
  const calls: any[] = [];
  const chunks = [
    { choices: [{ index: 0, delta: { tool_calls: [{ index: 0, id: "call_1", function: { name: "lookup_number", arguments: '{"label":' } }] } }] },
    { choices: [{ index: 0, finish_reason: "tool_calls", delta: { tool_calls: [{ index: 0, function: { arguments: '"azul"}' } }] } }] },
  ];
  const handler = createHandler({} as BrowserContext, async (_, selected, payload) => {
    calls.push({ selected, payload });
    return {
      status: 200, headers: { "content-type": "text/event-stream" },
      body: Buffer.from(chunks.map(chunk => "data: " + JSON.stringify(chunk) + "\n\n").join("") + "data: [DONE]\n\n"),
    };
  });
  const post = (path: string, payload: object) =>
    handler(new Request("http://localhost/v1/" + path, { method: "POST", body: JSON.stringify({ model, ...payload }) }));

  const openAI = await post("chat/completions", { messages: conversation, tools: [customTool] });
  const call = (await openAI.json()).choices[0].message.tool_calls[0];
  expect(calls[0].selected).toBe(model);
  expect(calls[0].payload.tools).toEqual([customTool]);
  expect(call.function.arguments).toBe('{"label":"azul"}');

  const claude = await post("messages", { messages: conversation, tools: [definition] });
  const message = await claude.json();
  expect(message.stop_reason).toBe("tool_use");
  expect(message.content).toEqual([{ type: "tool_use", id: "call_1", name: "lookup_number", input: { label: "azul" } }]);

  const streamed = await post("messages", {
    stream: true, tools: [definition],
    messages: [
      ...conversation,
      { role: "assistant", content: message.content },
      { role: "user", content: [{ type: "tool_result", tool_use_id: "call_1", content: "42" }] },
    ],
  });
  expect(calls[2].payload.messages.slice(1)).toEqual([
    { role: "assistant", content: null, tool_calls: [call] },
    { role: "tool", tool_call_id: "call_1", content: "42" },
  ]);
  expect(streamed.headers.get("content-type")).toBe("text/event-stream");
  const wire = await streamed.text();
  expect(wire).toContain('"type":"input_json_delta"');
  expect(wire).toContain("event: message_stop");
});
