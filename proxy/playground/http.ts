import type { BrowserContext, Request as BrowserRequest } from "playwright";
import { models, predictionPattern, selectModel, submitPrompt, type Model } from "./cli";

type Json = Record<string, any>;

function object(value: unknown, field: string): Json {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(field + " deve ser um objeto.");
  }
  return value as Json;
}

function blocks(value: unknown): Json[] {
  if (typeof value === "string") return [{ type: "text", text: value }];
  if (!Array.isArray(value)) throw new Error("content deve ser texto ou uma lista de blocos.");
  return value.map(block => object(block, "content block"));
}

function textBlock(block: Json): string {
  if (block.type !== "text" || typeof block.text !== "string") {
    throw new Error("Bloco de texto inválido ou não suportado.");
  }
  return block.text;
}

function claudeRequest(input: Json): Json {
  const { messages, system, tools, tool_choice, stop_sequences, ...options } = input;
  const result: Json = {
    model: options.model,
    max_tokens: options.max_tokens,
    temperature: options.temperature,
    top_p: options.top_p,
    stream: options.stream,
    stop: stop_sequences,
    messages: [],
  };
  if (system !== undefined) {
    result.messages.push({ role: "system", content: blocks(system).map(textBlock).join("\n") });
  }
  for (const item of messages) {
    const { role, content } = object(item, "message");
    if (role !== "assistant" && role !== "user") throw new Error("role inválido.");
    const parts = blocks(content);
    const text: string[] = [];
    const calls: Json[] = [];
    for (const part of parts) {
      if (part.type === "tool_use" && role === "assistant") {
        calls.push({
          id: part.id, type: "function",
          function: { name: part.name, arguments: JSON.stringify(object(part.input, "tool input")) },
        });
      } else if (part.type === "tool_result" && role === "user") {
        if (typeof part.tool_use_id !== "string") throw new Error("tool_use_id inválido.");
        const output = part.content === undefined ? "" : blocks(part.content).map(textBlock).join("\n");
        result.messages.push({
          role: "tool", tool_call_id: part.tool_use_id,
          content: part.is_error ? "Error: " + output : output,
        });
      } else {
        text.push(textBlock(part));
      }
    }
    if (text.length || calls.length) {
      result.messages.push({
        role, content: text.length ? text.join("\n") : null,
        ...(calls.length ? { tool_calls: calls } : {}),
      });
    }
  }
  if (tools !== undefined) {
    if (!Array.isArray(tools)) throw new Error("tools deve ser uma lista.");
    result.tools = tools.map(item => {
      const tool = object(item, "tool");
      if ((tool.type && tool.type !== "custom") || typeof tool.name !== "string" || !tool.name) {
        throw new Error("Use ferramentas personalizadas com nome e input_schema.");
      }
      return {
        type: "function",
        function: { name: tool.name, description: tool.description, parameters: object(tool.input_schema, "input_schema") },
      };
    });
  }
  if (tool_choice !== undefined) {
    const choice = object(tool_choice, "tool_choice");
    if (choice.type === "tool" && typeof choice.name === "string") {
      result.tool_choice = { type: "function", function: { name: choice.name } };
    } else if (["auto", "any", "none"].includes(choice.type)) {
      result.tool_choice = choice.type === "any" ? "required" : choice.type;
    } else {
      throw new Error("tool_choice inválido.");
    }
    if (choice.disable_parallel_tool_use) result.parallel_tool_calls = false;
  }
  return result;
}

async function generate(context: BrowserContext, model: Model, input: Json, signal: AbortSignal) {
  const page = await context.newPage();
  const close = () => { void page.close().catch(() => {}); };
  signal.addEventListener("abort", close, { once: true });
  try {
    signal.throwIfAborted();
    await page.goto(models[model], { waitUntil: "domcontentloaded", timeout: 30_000 });
    let prediction: BrowserRequest | undefined;
    await page.route(predictionPattern, async route => {
      const request = route.request();
      if (request.method() !== "POST") return route.continue();
      if (prediction) return route.abort();
      prediction = request;
      // O Playground usa SSE. A resposta JSON fica a cargo do proxy.
      const payload = { ...request.postDataJSON(), ...input, model, stream: true };
      if (!input.tools?.length) {
        delete payload.tools;
        delete payload.tool_choice;
      }
      await route.continue({ postData: JSON.stringify(payload) });
    });

    const matches = (request: BrowserRequest) => request === prediction;
    const lastUser = input.messages.findLast((message: Json | null) => message?.role === "user");
    const text = typeof lastUser?.content === "string" ? lastUser.content : "";
    const [completed] = await Promise.all([
      Promise.race([
        page.waitForEvent("requestfinished", { predicate: matches, timeout: 240_000 }),
        page.waitForEvent("requestfailed", { predicate: matches, timeout: 240_000 }).then(() => {
          throw new Error("O navegador interrompeu a requisição do Playground.");
        }),
      ]),
      submitPrompt(page, text.trim().slice(0, 1000) || "Continue.", false, false),
    ]);
    const response = await completed.response();
    if (!response) throw new Error("O Playground não retornou uma resposta.");
    // shortcut: Playwright exposes the full body after completion, use incremental Chromium capture if clients need live deltas.
    return { status: response.status(), headers: response.headers(), body: await response.body() };
  } finally {
    signal.removeEventListener("abort", close);
    await page.close().catch(() => {});
  }
}

function completionFromStream(raw: string): Json {
  const result: Json = { object: "chat.completion", choices: [] };
  for (const line of raw.split(/\r?\n/)) {
    if (!line.startsWith("data:")) continue;
    const data = line.slice(5).trim();
    if (!data || data === "[DONE]") continue;
    const chunk = JSON.parse(data);
    if (chunk.error) throw new Error(chunk.error.message ?? "Erro no stream do Playground.");
    result.id ??= chunk.id;
    result.created ??= chunk.created;
    result.model ??= chunk.model;
    if (chunk.usage) result.usage = chunk.usage;
    for (const part of chunk.choices ?? []) {
      const choice = result.choices[part.index ?? 0] ??= {
        index: part.index ?? 0, finish_reason: null, message: { role: "assistant", content: null },
      };
      choice.finish_reason = part.finish_reason ?? choice.finish_reason;
      if (part.stop_reason != null) choice.stop_reason = part.stop_reason;
      const message = choice.message;
      if (part.delta?.content) message.content = (message.content ?? "") + part.delta.content;
      if (part.delta?.reasoning_content) {
        message.reasoning_content = (message.reasoning_content ?? "") + part.delta.reasoning_content;
      }
      for (const delta of part.delta?.tool_calls ?? []) {
        message.tool_calls ??= [];
        const tool = message.tool_calls[delta.index ?? 0] ??= {
          type: "function", function: { name: "", arguments: "" },
        };
        tool.id ??= delta.id;
        tool.function.name += delta.function?.name ?? "";
        tool.function.arguments += delta.function?.arguments ?? "";
      }
    }
  }
  if (!result.choices.length || result.choices.some((choice: Json) => !choice.finish_reason)) {
    throw new Error("Resposta de geração incompleta.");
  }
  return result;
}

function claudeMessage(result: Json, model: Model): Json {
  const choice = result.choices?.[0];
  if (!choice?.message || !choice.finish_reason) throw new Error("Resposta de geração incompleta.");
  const message = choice.message;
  const content: Json[] = [];
  if (message.content) content.push({ type: "text", text: message.content });
  for (const tool of message.tool_calls ?? []) {
    const args = tool.function.arguments;
    let input: Json = {};
    try {
      input = object(JSON.parse(args || "{}"), "tool input");
    } catch (error) {
      if (choice.finish_reason !== "length") throw error;
    }
    content.push({ type: "tool_use", id: tool.id, name: tool.function.name, input });
  }
  const sequence = choice.finish_reason === "stop" && typeof choice.stop_reason === "string"
    ? choice.stop_reason : null;
  const reasons: Record<string, string> = { stop: "end_turn", length: "max_tokens", tool_calls: "tool_use", content_filter: "refusal" };
  return {
    id: result.id ?? "msg_" + crypto.randomUUID(),
    type: "message", role: "assistant", model, content,
    stop_reason: sequence ? "stop_sequence" : reasons[choice.finish_reason] ?? "end_turn",
    stop_sequence: sequence,
    usage: { input_tokens: result.usage?.prompt_tokens ?? 0, output_tokens: result.usage?.completion_tokens ?? 0 },
  };
}

function claudeStream(message: Json): Response {
  const events: string[] = [];
  const send = (type: string, data: Json) => events.push("event: " + type + "\ndata: " + JSON.stringify({ type, ...data }) + "\n\n");
  const { content, stop_reason, stop_sequence, usage } = message;
  send("message_start", { message: { ...message, content: [], stop_reason: null, stop_sequence: null, usage: { ...usage, output_tokens: 0 } } });
  content.forEach((block: Json, index: number) => {
    const isTool = block.type === "tool_use";
    send("content_block_start", { index, content_block: isTool ? { ...block, input: {} } : { ...block, text: "" } });
    send("content_block_delta", {
      index, delta: isTool
        ? { type: "input_json_delta", partial_json: JSON.stringify(block.input) }
        : { type: "text_delta", text: block.text },
    });
    send("content_block_stop", { index });
  });
  send("message_delta", { delta: { stop_reason, stop_sequence }, usage: { output_tokens: usage.output_tokens } });
  send("message_stop", {});
  return new Response(events.join(""), { headers: { "content-type": "text/event-stream", "cache-control": "no-cache" } });
}

function errorResponse(claude: boolean, status: number, message: string, headers?: HeadersInit) {
  const type = ({
    400: "invalid_request_error", 401: "authentication_error", 403: "permission_error",
    404: "not_found_error", 413: "request_too_large", 422: "invalid_request_error",
    429: "rate_limit_error", 503: "overloaded_error",
  } as Record<number, string>)[status] ?? "api_error";
  const error = { type, message };
  return Response.json(claude ? { type: "error", error } : { error }, { status, headers });
}

export function createHandler(context: BrowserContext, predict = generate) {
  let active = 0;
  return async (request: Request): Promise<Response> => {
    const { pathname, hostname } = new URL(request.url);
    const claude = pathname === "/v1/messages";
    if (!["127.0.0.1", "localhost"].includes(hostname) || request.headers.has("origin") || request.headers.get("sec-fetch-site") === "cross-site") {
      return errorResponse(claude, 403, "Use um cliente local.");
    }
    if (request.method === "GET" && pathname === "/v1/models") {
      return Response.json({ object: "list", data: Object.keys(models).map(id => ({ id, object: "model", owned_by: id.split("/")[0], created: 0 })) });
    }
    if (request.method !== "POST" || (!claude && pathname !== "/v1/chat/completions")) {
      return errorResponse(claude, 404, "Endpoint desconhecido.");
    }

    let model: Model;
    let input: Json;
    try {
      input = object(await request.json(), "request");
      model = selectModel(input.model);
      if (!Array.isArray(input.messages) || !input.messages.length) {
        throw new Error("messages deve ser uma lista não vazia.");
      }
      if (input.stream !== undefined && typeof input.stream !== "boolean") {
        throw new Error("stream deve ser um booleano.");
      }
      input = claude ? claudeRequest(input) : input;
      input.model = model;
      input.stream ??= false;
    } catch (error) {
      return errorResponse(claude, 400, error instanceof SyntaxError ? "JSON inválido." : (error as Error).message);
    }

    if (active >= 4) return errorResponse(claude, 429, "O Playground está ocupado.", { "retry-after": "5" });
    active++;
    try {
      const response = await predict(context, model, input, request.signal);
      const headers = new Headers();
      for (const name of ["content-type", "cache-control", "retry-after"]) {
        if (response.headers[name]) headers.set(name, response.headers[name]);
      }
      const upstreamStream = headers.get("content-type")?.includes("text/event-stream");
      if (!claude) {
        if (response.status === 200 && upstreamStream && !input.stream) {
          return Response.json(completionFromStream(response.body.toString("utf8")));
        }
        return new Response(response.body, { status: response.status, headers });
      }
      const body = response.body.toString("utf8");
      if (response.status >= 400) {
        const problem = await new Response(body).json().catch(() => null);
        const message = problem?.error?.message ?? problem?.detail ?? "O Playground recusou a requisição.";
        const retryAfter = headers.get("retry-after");
        return errorResponse(true, response.status, message, retryAfter ? { "retry-after": retryAfter } : undefined);
      }
      const message = claudeMessage(upstreamStream ? completionFromStream(body) : JSON.parse(body), model);
      return input.stream ? claudeStream(message) : Response.json(message);
    } catch (error) {
      const message = (error as Error).message.split("\n")[0];
      return errorResponse(claude, /Timeout/.test(message) ? 504 : 502, message);
    } finally {
      active--;
    }
  };
}

export async function serveProxy(context: BrowserContext) {
  const handler = createHandler(context);
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: Number(process.env.PLAYGROUND_PORT ?? 8788),
    maxRequestBodySize: 16 * 1024 * 1024,
    fetch(request, server) {
      server.timeout(request, 0);
      return handler(request);
    },
  });
  console.error("Aurea Playground proxy at " + server.url);
  await new Promise<void>(resolve => {
    const stop = () => {
      process.off("SIGINT", stop);
      process.off("SIGTERM", stop);
      void server.stop(true);
      resolve();
    };
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
    context.once("close", stop);
  });
}
