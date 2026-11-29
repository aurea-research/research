import { mkdir, readFile, readlink, rm, stat, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline/promises";
import { chromium, type BrowserContext, type Page, type Request } from "playwright";

export const models = {
  "moonshotai/kimi-k3.1-pro": "https://build.nvidia.com/moonshotai/kimi-k3_1-pro/playground",
  "minimaxai/minimax-m3.1-flash": "https://build.nvidia.com/minimaxai/minimax-m3.1-flash/playground",
} as const;
export type Model = keyof typeof models;
export const defaultModel: Model = "moonshotai/kimi-k3.1-pro";
export const predictionPattern = /^https:\/\/buildapi\.ngc\.nvidia\.com\/v2\/predict\//;

export function selectModel(value: unknown = defaultModel): Model {
  if (typeof value === "string" && Object.hasOwn(models, value)) return value as Model;
  throw new Error("Modelo inválido. Escolha " + Object.keys(models).join(" ou ") + ".");
}

type LaunchOptions = Parameters<typeof chromium.launchPersistentContext>[1];

type Paths = {
  profile: string;
  worker: string;
  request: string;
  ready: string;
  done: string;
};

const sleep = (ms: number) => new Promise<void>(resolve => { setTimeout(resolve, ms); });

const message = (error: unknown) => (error instanceof Error ? error.message : String(error));

async function exists(path: string) {
  try {
    await stat(path);
    return true;
  } catch {
    return false;
  }
}

async function waitForFile(path: string, timeoutMs: number) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await exists(path)) return;
    await sleep(500);
  }
  throw new Error(`Tempo esgotado aguardando ${path}`);
}

async function runningWorkerPid(workerFile: string) {
  try {
    const { pid } = JSON.parse(await readFile(workerFile, "utf8"));
    if (typeof pid !== "number") return null;
    process.kill(pid, 0);
    if (process.platform === "linux") {
      const cmdline = await readFile(`/proc/${pid}/cmdline`, "utf8");
      if (!cmdline.includes("cli.ts")) return null;
    }
    return pid;
  } catch {
    return null;
  }
}

/** PID do Chromium que segura o perfil, lido do SingletonLock. */
async function profileOwner(profile: string) {
  try {
    const target = await readlink(join(profile, "SingletonLock"));
    const pid = Number(target.split("-").pop());
    if (!Number.isInteger(pid) || pid <= 0) return null;
    try {
      process.kill(pid, 0);
    } catch {
      return null;
    }
    return pid;
  } catch {
    return null;
  }
}

async function waitProfileFree(profile: string, timeoutMs: number) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await profileOwner(profile) === null) return;
    await sleep(500);
  }
  const owner = await profileOwner(profile);
  throw new Error(`O perfil do Chromium continua em uso (pid ${owner ?? "desconhecido"}).`);
}

async function main() {
  const [command, ...args] = Bun.argv.slice(2);
  let headed = command === "login";
  let tools = false;
  let model = defaultModel;
  if (command === "models" && args.length === 0) {
    console.log(Object.keys(models).join("\n"));
    return;
  }
  while (args[0]?.startsWith("--")) {
    const flag = args.shift();
    if (flag === "--model" && command !== "serve" && args[0]) model = selectModel(args.shift());
    else if (flag === "--headed" && (command === "ask" || command === "worker")) headed = true;
    else if (flag === "--tools" && command === "ask") tools = true;
    else throw new Error("Opção inválida: " + flag);
  }
  const prompt = args.join(" ").trim();
  if (!(command === "ask" ? prompt : ["login", "worker", "serve"].includes(command) && !prompt)) {
    throw new Error('Aurea Playground\nUsage: bun run playground models | login [--model ID] | ask [--model ID] [--headed] [--tools] "Your prompt" | serve');
  }
  if (command === "login" && !process.stdin.isTTY) {
    throw new Error("Execute o login em um terminal interativo.");
  }

  const state = join(process.env.XDG_STATE_HOME || join(homedir(), ".local", "state"), "distill-llm");
  const profile = join(state, "nvidia-playground");
  await mkdir(profile, { recursive: true, mode: 0o700 });
  const paths: Paths = {
    profile,
    worker: join(state, "worker.json"),
    request: join(state, "reauth.request"),
    ready: join(state, "reauth.ready"),
    done: join(state, "reauth.done"),
  };
  const options: LaunchOptions = {
    executablePath: process.env.CHROMIUM_PATH || Bun.which("chromium") || undefined,
    headless: !headed,
  };

  if (command === "worker") {
    await runWorker(paths, options, model);
    return;
  }
  if (command === "login") {
    await runLogin(paths, options, model);
    return;
  }

  const owner = await profileOwner(profile);
  if (owner !== null) {
    throw new Error(`O perfil do Chromium está em uso (pid ${owner}). Pare a destilação ou use ./reauth para reautenticar com ela rodando.`);
  }
  const context = await chromium.launchPersistentContext(profile, options);
  try {
    if (command === "serve") {
      const { serveProxy } = await import("./http");
      await serveProxy(context);
      return;
    }
    const page = context.pages()[0] ?? await context.newPage();
    await page.goto(models[model], { waitUntil: "domcontentloaded", timeout: 30_000 });
    console.log(await ask(page, prompt, headed, tools, false, model));
  } finally {
    await context.close().catch(() => {});
  }
}

let lastDiagnostic = 0;

/** Salva uma captura e a URL quando uma amostra falha (no máximo uma por minuto). */
async function diagnose(page: Page, id: string, paths: Paths) {
  const now = Date.now();
  if (now - lastDiagnostic < 60_000) return;
  lastDiagnostic = now;
  const dir = join(paths.profile, "..", "diagnostics");
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const stamp = new Date().toISOString().replace(/[:.]/g, "-");
  const base = join(dir, `${stamp}-${id}`);
  const url = page.url();
  const title = await page.title().catch(() => "");
  await writeFile(`${base}.json`, JSON.stringify({ id, url, title }, null, 2)).catch(() => {});
  await page.screenshot({ path: `${base}.png` }).catch(() => {});
  console.error(`Playground ${id}: diagnóstico salvo em ${base}.png (${url})`);
}

async function runLogin(paths: Paths, options: LaunchOptions, model: Model) {
  const workerPid = await runningWorkerPid(paths.worker);
  if (workerPid !== null) {
    await rm(paths.ready, { force: true });
    await rm(paths.done, { force: true });
    await writeFile(paths.request, String(process.pid));
    console.error("Playground: destilação ativa — aguardando ela liberar o perfil...");
    try {
      await waitForFile(paths.ready, 180_000);
    } catch (error) {
      await rm(paths.request, { force: true }).catch(() => {});
      throw new Error(`A destilação não liberou o perfil a tempo. ${message(error)}`);
    }
  } else {
    await rm(paths.worker, { force: true }).catch(() => {});
    await rm(paths.request, { force: true }).catch(() => {});
    await rm(paths.ready, { force: true }).catch(() => {});
    await rm(paths.done, { force: true }).catch(() => {});
    const owner = await profileOwner(paths.profile);
    if (owner !== null) {
      throw new Error(
        `O perfil do Chromium está em uso (pid ${owner}) e não há worker de reautenticação ativo. ` +
        "Se a destilação está rodando, reinicie o serviço uma vez (./restart) para carregar o worker novo e tente ./reauth de novo.",
      );
    }
  }

  await waitProfileFree(paths.profile, 120_000);
  const context = await chromium.launchPersistentContext(paths.profile, options);
  try {
    const page = context.pages()[0] ?? await context.newPage();
    await page.goto(models[model], { waitUntil: "domcontentloaded", timeout: 30_000 });
    console.error("Conclua o login e qualquer desafio na janela. Quando terminar, pressione Enter aqui.");
    const terminal = createInterface({ input: process.stdin, output: process.stderr });
    try {
      await Promise.race([terminal.question(""), context.waitForEvent("close", { timeout: 0 })]);
    } finally {
      terminal.close();
    }
  } finally {
    await context.close().catch(() => {});
    if (workerPid !== null) {
      await rm(paths.ready, { force: true }).catch(() => {});
      await writeFile(paths.done, String(process.pid)).catch(() => {});
      console.error("Playground: login concluído; a destilação vai recarregar a sessão agora.");
    }
  }
}

async function runWorker(paths: Paths, options: LaunchOptions, defaultWorkerModel: Model) {
  let context: BrowserContext | undefined;
  let gate: Promise<void> = Promise.resolve();
  let releaseGate: (() => void) | null = null;
  let reauthing = false;
  let launching = false;
  const jobs = new Set<Promise<void>>();

  const launch = async () => {
    await waitProfileFree(paths.profile, 120_000);
    const active = await chromium.launchPersistentContext(paths.profile, options);
    active.on("close", () => {
      if (!reauthing) context = undefined;
    });
    context = active;
    await writeFile(paths.worker, JSON.stringify({ pid: process.pid, startedAt: new Date().toISOString() }));
  };

  const launchWithRetry = async () => {
    let lastError: unknown;
    for (let attempt = 1; attempt <= 10; attempt++) {
      try {
        await launch();
        return;
      } catch (error) {
        lastError = error;
        console.error(`Playground: falha ao abrir o navegador (${attempt}/10): ${message(error)}`);
        await sleep(2_000);
      }
    }
    throw lastError;
  };

  const ensureBrowser = async () => {
    if (context || launching || reauthing) return;
    launching = true;
    try {
      await launchWithRetry();
      console.error("Playground: navegador reaberto automaticamente.");
    } catch (error) {
      console.error(`Playground: não foi possível reabrir o navegador: ${message(error)}`);
    } finally {
      launching = false;
    }
  };

  const reauthenticate = async () => {
    // Nunca dispute o perfil com uma abertura de navegador em andamento.
    while (launching) await sleep(200);
    if (reauthing) return;
    reauthing = true;
    console.error("Playground: reautenticação solicitada — drenando requisições em voo...");
    gate = new Promise<void>(resolve => { releaseGate = resolve; });
    await Promise.race([Promise.allSettled([...jobs]), sleep(20_000)]);
    await context?.close().catch(() => {});
    context = undefined;
    await rm(paths.request, { force: true });
    await writeFile(paths.ready, String(process.pid));
    console.error("Playground: perfil liberado — faça o login e pressione Enter no terminal do reauth.");
    try {
      await waitForFile(paths.done, 30 * 60_000);
      await rm(paths.done, { force: true });
      console.error("Playground: login concluído — recarregando a sessão com os dados novos...");
      await launchWithRetry();
      console.error("Playground: sessão recarregada; retomando a destilação.");
    } finally {
      await rm(paths.ready, { force: true }).catch(() => {});
      releaseGate?.();
      releaseGate = null;
      reauthing = false;
    }
  };

  await rm(paths.done, { force: true }).catch(() => {});
  await rm(paths.ready, { force: true }).catch(() => {});

  await launchWithRetry();

  const watcher = setInterval(() => {
    if (reauthing) return;
    exists(paths.request)
      .then(found => {
        if (found) {
          void reauthenticate().catch(error => console.error(`Playground: reautenticação falhou: ${message(error)}`));
          return;
        }
        void ensureBrowser();
      })
      .catch(() => {});
  }, 1_000);

  try {
    const input = createInterface({ input: process.stdin });
    for await (const line of input) {
      if (jobs.size >= 2) await Promise.race(jobs);
      const { id, prompt, tools, model } = JSON.parse(line);
      const job = (async () => {
        await gate;
        const active = context;
        if (!active) throw new Error("Navegador indisponível durante a reautenticação.");
        const page = await active.newPage();
        try {
          const selected = selectModel(model ?? defaultWorkerModel);
          const answer = await ask(page, prompt, false, tools === true, true, selected,
            selected === "minimaxai/minimax-m3.1-flash" ? 180_000 : undefined);
          console.log(JSON.stringify({ id, answer }));
        } catch (error) {
          await diagnose(page, id, paths).catch(() => {});
          throw error;
        } finally {
          await page.close().catch(() => {});
        }
      })().catch(error => {
        const reason = message(error).match(/HTTP \d{3}|CAPTCHA exigido|Aviso de uso pendente|aviso de privacidade|Falha ao [^.]+|Resposta de geração incompleta/)?.[0];
        console.error(`Playground ${id}: ${reason ?? "falha no navegador ou resposta incompleta"}`);
        console.log(JSON.stringify({ id }));
      });
      jobs.add(job);
      void job.then(() => jobs.delete(job));
    }
    await Promise.all(jobs);
  } finally {
    clearInterval(watcher);
    await rm(paths.worker, { force: true }).catch(() => {});
    await context?.close().catch(() => {});
  }
}

function generationEvents(body: string, streaming: boolean) {
  const payloads = streaming
    ? body.split(/\r?\n/).filter(line => line.startsWith("data:")).map(line => line.slice(5).trim())
    : [body];
  return payloads.filter(data => data && data !== "[DONE]").map(data => JSON.parse(data));
}

export async function submitPrompt(page: Page, prompt: string, headed: boolean, tools: boolean, setStage: (stage: string) => void = () => {}) {
  const consent = page.locator("dialog[open] button").filter({ hasText: /^Acknowledge & Continue$/ });
  const privacy = page.locator("#onetrust-banner-sdk, #onetrust-pc-sdk").filter({ visible: true });
  // O textarea é renderizado no servidor. O painel Tools só existe após a hidratação.
  const toolsButton = page.locator('button[aria-controls="tools-side-panel"]');
  await toolsButton.waitFor({ state: "attached", timeout: 30_000 });
  if (headed) {
    console.error("O CLI vai preencher e enviar o prompt. Conclua qualquer aviso ou verificação na janela.");
    await consent.waitFor({ state: "hidden", timeout: 60_000 });
    await privacy.first().waitFor({ state: "hidden", timeout: 60_000 });
  } else {
    if (await consent.isVisible()) throw new Error("Aviso de uso pendente (Acknowledge & Continue).");
    if (await privacy.count()) throw new Error("O aviso de privacidade está aberto. Escolha sua preferência na janela.");
  }

  if (tools) {
    setStage("ativar as ferramentas");
    const panel = page.locator("#tools-side-panel");
    const toggle = panel.getByRole("switch", { name: /Activate All Tools|tools enabled/i });
    for (let attempt = 0; ; attempt++) {
      await toolsButton.click({ timeout: 10_000 });
      try {
        await toggle.check({ timeout: 5_000 });
        break;
      } catch (error) {
        // As opções do modelo podem substituir o painel durante a inicialização.
        if (attempt > 0 || await panel.isVisible()) throw error;
      }
    }
    await panel.getByRole("button", { name: "Close Side Panel" }).click({ timeout: 10_000 });
    await panel.waitFor({ state: "hidden", timeout: 10_000 });
  }

  setStage("preencher o campo do chat");
  const textbox = page.getByRole("textbox", { name: "chat prompt", exact: true });
  const send = page.getByRole("button", { name: "Send", exact: true });
  const text = prompt.replace(/\r\n?/g, "\n");
  await textbox.fill(text, { timeout: 10_000 });
  if (await textbox.inputValue() !== text) {
    throw new Error("O campo do chat não reteve o prompt completo.");
  }
  setStage("clicar em Send");
  await send.click({ timeout: 10_000 });
  setStage("aguardar a requisição de geração");
}

export async function ask(
  page: Page, prompt: string, headed: boolean, tools: boolean, navigate = true, model: Model = defaultModel,
  timeout = headed ? 300_000 : tools ? 180_000 : 90_000,
) {
  if (navigate) await page.goto(models[model], { waitUntil: "domcontentloaded", timeout: 30_000 });
  const hint = "Para interagir com a página, use bun run playground ask --headed com o mesmo prompt.";
  const matches = (request: Request) => predictionPattern.test(request.url()) && request.method() === "POST";
  let stage = "preparar o chat";
  const isFinal = async (request: Request) => {
    if (!matches(request)) return false;
    const response = await request.response();
    if (!response?.ok()) return true;
    const streaming = response.headers()["content-type"]?.includes("text/event-stream") ?? false;
    const events = generationEvents(await response.text(), streaming);
    if (events.some(event => event.error)) return true;
    if (!events.some(event => event.choices?.[0]?.finish_reason === "tool_calls")) return true;
    stage = "aguardar a resposta após a chamada de ferramenta";
    return false;
  };
  let response;
  try {
    const [completed] = await Promise.all([
      Promise.race([
        page.waitForEvent("requestfinished", { predicate: isFinal, timeout }),
        page.waitForEvent("requestfailed", { predicate: matches, timeout }).then(request => {
          throw new Error(`Requisição interrompida pelo navegador (${request.failure()?.errorText}).`);
        }),
      ]),
      submitPrompt(page, prompt, headed, tools, value => { stage = value; }).catch(error => {
        if (!headed || page.isClosed() || stage !== "clicar em Send") throw error;
        console.error("O prompt foi preenchido. Se necessário, feche os avisos e clique em Send na janela.");
      }),
    ]);
    response = await completed.response();
  } catch (error) {
    if (headed && page.isClosed()) {
      throw new Error("A janela fechou antes de o CLI receber a resposta. Na próxima execução, deixe a janela aberta até a resposta aparecer no terminal.");
    }
    const detail = error instanceof Error ? error.message.split("\n")[0] : String(error);
    throw new Error(`Falha ao ${stage}. ${detail} ${hint}`);
  }

  if (!response?.ok()) {
    const status = response?.status() ?? "indisponível";
    const problem = await response?.json().catch(() => null);
    const captcha = problem?.detail === "Captcha required" ? " CAPTCHA exigido." : "";
    throw new Error(`A NVIDIA recusou a requisição (HTTP ${status}).${captcha} ${hint}`);
  }
  const body = await response.text();
  if (!response.headers()["content-type"]?.includes("text/event-stream")) {
    if (!navigate) return body;
    const result = JSON.parse(body);
    const choice = result.choices?.[0];
    if (choice?.finish_reason !== "stop" || typeof choice.message?.content !== "string") {
      throw new Error("Resposta de geração incompleta.");
    }
    return choice.message.content;
  }
  let answer = "";
  let finishReason;
  for (const event of generationEvents(body, true)) {
    if (event.error) throw new Error("A NVIDIA retornou um erro durante a geração.");
    finishReason = event.choices?.[0]?.finish_reason ?? finishReason;
    answer += event.choices?.[0]?.delta?.content ?? "";
  }
  if (!answer || (navigate && finishReason !== "stop")) throw new Error("Resposta de geração incompleta.");
  return answer;
}

if (import.meta.main) main().catch(error => {
  console.error(error instanceof Error ? error.message : error);
  process.exitCode = 1;
});
