import { createReadStream } from "node:fs";
import { stat } from "node:fs/promises";

const seedsPath = process.env.DISTILL_SEEDS || "seeds.jsonl";
const datasetPath = process.env.DISTILL_OUTPUT || "dataset_nvidia_distill.jsonl";
const once = process.argv.includes("--once");

type Row = { id: string; teacher?: string; worker?: string; provider?: string; model?: string };

async function readRows(path: string, start: number, end: number, onRow: (row: Row) => void) {
  if (start >= end) return start;

  let offset = start;
  let pending = Buffer.alloc(0);
  for await (const chunk of createReadStream(path, { start, end: end - 1 })) {
    const data = pending.length ? Buffer.concat([pending, chunk]) : chunk;
    let cursor = 0;
    for (let newline = data.indexOf(10); newline !== -1; newline = data.indexOf(10, cursor)) {
      try {
        const row = JSON.parse(data.toString("utf8", cursor, newline));
        if (typeof row?.id === "string") onRow(row);
      } catch (error) {
        if (!(error instanceof SyntaxError)) throw error;
      }
      cursor = newline + 1;
    }
    offset += cursor;
    pending = data.subarray(cursor);
  }

  // O gerador garante newline para as sementes. No dataset, releia a última
  // linha na próxima consulta se o coletor ainda estiver escrevendo.
  return offset;
}

const seeds = new Set<string>();
const completed = new Map<string, string>();
let seedVersion = "";
let datasetIdentity = "";
let offset = 0;
let lastSize = 0;
let previous = "";
const rateWindow: { time: number; done: number }[] = [];

try {
  do {
    const source = await stat(seedsPath);
    const version = `${source.dev}:${source.ino}:${source.size}:${source.mtimeMs}`;
    if (version !== seedVersion) {
      seeds.clear();
      await readRows(seedsPath, 0, source.size, ({ id }) => seeds.add(id));
      seedVersion = version;
    }

    const dataset = await stat(datasetPath).catch((error) => {
      if (error.code === "ENOENT") return undefined;
      throw error;
    });
    const identity = dataset ? `${dataset.dev}:${dataset.ino}` : "";
    const size = dataset?.size ?? 0;
    if (identity !== datasetIdentity || size < lastSize) {
      completed.clear();
      offset = 0;
      datasetIdentity = identity;
    }
    offset = await readRows(datasetPath, offset, size, ({ id, teacher, worker, provider, model }) => {
      if (completed.has(id)) return;
      const [route, legacyModel] = typeof teacher === "string" ? teacher.split(/:(.*)/s) : [];
      const legacyProvider = route === "nv_direct" || route === "nv_warp" || route === "playground"
        ? "nvidia" : route === "gm_direct" ? "gemini" : undefined;
      completed.set(id, `worker=${worker ?? "—"} | modelo=${model ?? legacyModel ?? "—"} | provedor=${provider ?? legacyProvider ?? "—"}${route ? ` | rota=${route}` : ""}`);
    });
    lastSize = size;

    let done = 0;
    let lastCompletion = "";
    for (const [id, attribution] of completed) {
      if (!seeds.has(id)) continue;
      done++;
      lastCompletion = attribution;
    }
    const percentage = seeds.size ? (100 * done / seeds.size).toFixed(2) : "0.00";
    const time = performance.now();
    const latest = rateWindow.at(-1);
    if (latest && done < latest.done) rateWindow.length = 0;
    rateWindow.push({ time, done });
    while (rateWindow.length > 1 && time - rateWindow[0].time > 10_000) {
      rateWindow.shift();
    }
    const first = rateWindow[0];
    const rate = time > first.time ? ((done - first.done) * 60_000 / (time - first.time)).toFixed(2) : "—";
    const line = `Distill FIM: ${done}/${seeds.size} amostras concluídas (${percentage}%) | ${rate} amostras/min${lastCompletion ? ` | Última amostra | ${lastCompletion}` : ""}`;
    if (line !== previous) {
      console.log(line);
      previous = line;
    }

    if (!once) await Bun.sleep(1000);
  } while (!once);
} catch (error) {
  console.error(error instanceof Error ? error.message : error);
  process.exitCode = 1;
}
