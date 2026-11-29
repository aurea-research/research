# /// script
# requires-python = ">=3.11"
# dependencies = [
#     "openai>=1.50.0",
#     "rapidfuzz>=3.9.0",
# ]
# ///

import asyncio
import json
import time
from itertools import islice
from pathlib import Path
from openai import AsyncOpenAI
from rapidfuzz import fuzz

client = AsyncOpenAI(
    api_key="ollama",
    base_url="http://localhost:11434/v1",
)

# Adicione aqui o seu modelo destilado depois de treinar (ex: "qwen-distill:latest")
CANDIDATE_MODELS = [
    "qwen2.5-coder:1.5b-base",
    "qwen-distill:latest",
]

EVAL_FILE = Path("eval_holdout.jsonl")
MAX_SAMPLES = 50  # 50 amostras levam ~40s no Ryzen 5 5625U


async def get_available_models() -> set[str]:
    resp = await client.models.list()
    return {m.id for m in resp.data}


async def evaluate_model(model: str, samples: list[dict]) -> dict:
    exact_matches = 0
    similarities = []
    ttfts = []
    tps_list = []
    total = len(samples)

    for idx, item in enumerate(samples, 1):
        expected = item["completion"].strip()
        start_time = time.perf_counter()
        first_token_time = None
        chunks = []

        stream = await client.completions.create(
            model=model,
            prompt=item["prompt"],
            max_tokens=128,
            temperature=0.0,
            stop=["<|endoftext|>", "<|fim_pad|>", "<|file_sep|>", "\n\n\n"],
            extra_body={"raw": True, "options": {"num_thread": 6}},
            stream=True,
        )

        async for chunk in stream:
            delta = chunk.choices[0].text or ""
            if delta and first_token_time is None:
                first_token_time = time.perf_counter()
            chunks.append(delta)

        end_time = time.perf_counter()
        output = "".join(chunks).strip()

        ttft_ms = ((first_token_time or end_time) - start_time) * 1000
        gen_time = max(end_time - (first_token_time or start_time), 1e-4)
        approx_tokens = max(len(output) / 3.5, 1)

        ttfts.append(ttft_ms)
        tps_list.append(approx_tokens / gen_time)

        first_line_out = output.splitlines()[0].strip() if output else ""
        first_line_exp = expected.splitlines()[0].strip() if expected else ""
        if first_line_out == first_line_exp and first_line_exp != "":
            exact_matches += 1

        similarities.append(fuzz.ratio(output, expected))
        print(f"\r   Progresso: {idx}/{total} | Último TTFT: {ttft_ms:.0f} ms", end="", flush=True)

    print()
    return {
        "model": model,
        "exact_match_1st_line": round((exact_matches / total) * 100, 2),
        "edit_similarity": round(sum(similarities) / total, 2),
        "avg_ttft_ms": round(sum(ttfts) / total, 1),
        "avg_tokens_per_sec": round(sum(tps_list) / total, 1),
    }


async def main():
    if not EVAL_FILE.exists():
        raise FileNotFoundError("Arquivo 'eval_holdout.jsonl' não encontrado.")

    available = await get_available_models()
    models_to_run = [m for m in CANDIDATE_MODELS if m in available]

    if not models_to_run:
        print(f"[!] Nenhum modelo encontrado no Ollama. Disponíveis: {available}")
        print("    Rode: ollama pull qwen2.5-coder:1.5b-base")
        return

    with EVAL_FILE.open(encoding="utf-8") as source:
        samples = [json.loads(line) for line in islice((line for line in source if line.strip()), MAX_SAMPLES)]
    if not samples:
        raise ValueError("Holdout vazio.")

    print(f"[*] Rodando benchmark em {len(samples)} exemplos (Ryzen 5 5625U - 6 threads)...\n")

    results = []
    for model in models_to_run:
        print(f"-> Avaliando: {model}")
        res = await evaluate_model(model, samples)
        results.append(res)

    print("\n=== RESULTADO DO BENCHMARK ===")
    header = f"{'Modelo':<30} | {'EM 1ª Linha':<11} | {'Similaridade':<12} | {'TTFT (ms)':<10} | {'Tok/s':<8}"
    print(header)
    print("-" * len(header))
    for r in results:
        print(
            f"{r['model']:<30} | "
            f"{r['exact_match_1st_line']:>9.1f}% | "
            f"{r['edit_similarity']:>10.1f}% | "
            f"{r['avg_ttft_ms']:>9.1f} | "
            f"{r['avg_tokens_per_sec']:>7.1f}"
        )


if __name__ == "__main__":
    asyncio.run(main())
