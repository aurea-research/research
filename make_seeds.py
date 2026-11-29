# /// script
# requires-python = ">=3.11"
# dependencies = []
# ///

import argparse
import hashlib
import json
import random
import subprocess
from tempfile import TemporaryDirectory
from pathlib import Path

# Extensões de código que você quer que o modelo domine
ALLOWED_EXTS = {".ts", ".tsx", ".js", ".jsx", ".go", ".qml", ".prisma", ".sql", ".py"}

# Pastas ignoradas
IGNORE_DIRS = {
    "node_modules", ".git", ".next", "dist", "build", ".venv",
    "__pycache__", ".turbo", ".cache", "target", "vendor"
}

random.seed(42)


def extract_fim_samples(file_path: Path, samples_per_file: int = 2) -> list[dict]:
    try:
        if file_path.stat().st_size > 128 * 1024:
            return []
        text = file_path.read_text(encoding="utf-8")
    except (OSError, UnicodeError):
        return []

    lines = text.splitlines()
    # Ignora arquivos muito curtos ou gigantes/minificados
    if len(lines) < 20 or len(lines) > 1200:
        return []

    results = []
    for _ in range(samples_per_file):
        # Escolhe uma linha de corte no meio do arquivo
        cut_line = random.randint(6, len(lines) - 6)
        # Pega de 1 a 8 linhas reais como o "gabarito" (completion)
        span = random.randint(1, min(8, len(lines) - cut_line - 2))

        prefix = "\n".join(lines[:cut_line]) + "\n"
        middle = "\n".join(lines[cut_line : cut_line + span])
        suffix = "\n" + "\n".join(lines[cut_line + span :])

        # Limita contexto para caber rápido no FIM e na CPU (últimas 60 linhas antes, 30 depois)
        prefix_trimmed = "\n".join(prefix.splitlines()[-60:]) + "\n"
        suffix_trimmed = "\n" + "\n".join(suffix.splitlines()[:30])

        if len(middle.strip()) < 10:
            continue

        fim_prompt = f"<|fim_prefix|>{prefix_trimmed}<|fim_suffix|>{suffix_trimmed}<|fim_middle|>"
        sample_id = hashlib.sha256(f"{file_path}:{cut_line}:{span}".encode()).hexdigest()[:16]

        results.append({
            "id": sample_id,
            "lang": file_path.suffix.lstrip("."),
            "file": str(file_path.name),
            "prompt": fim_prompt,
            "ground_truth": middle,  # Guardado só para o benchmark (não vai pro professor)
        })

    return results


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("roots", nargs="+", type=Path)
    parser.add_argument("--output-dir", type=Path, required=True)
    args = parser.parse_args()
    output = args.output_dir
    output.mkdir(parents=True, exist_ok=True)
    if any((output / name).exists() for name in ("seeds.jsonl", "eval_holdout.jsonl")):
        parser.error("Escolha um diretório sem sementes ou holdout.")
    roots = [root.expanduser().resolve(strict=True) for root in args.roots]
    seen_files = set()
    counts = [0, 0]
    with TemporaryDirectory(dir=output) as staging:
        train_path = Path(staging) / "seeds.jsonl"
        eval_path = Path(staging) / "eval_holdout.jsonl"
        with train_path.open("w", encoding="utf-8") as train, eval_path.open("w", encoding="utf-8") as holdout:
            for root in roots:
                tracked = subprocess.check_output(["git", "-C", str(root), "ls-files", "-z"])
                for name in tracked.split(b"\0"):
                    path = root / name.decode(errors="surrogateescape")
                    if path.suffix not in ALLOWED_EXTS or IGNORE_DIRS.intersection(path.relative_to(root).parts):
                        continue
                    if not path.is_file() or not path.resolve().is_relative_to(root) or path.stat().st_size > 128 * 1024:
                        continue
                    digest = hashlib.sha256(path.read_bytes()).digest()
                    if digest in seen_files:
                        continue
                    seen_files.add(digest)
                    is_eval = int.from_bytes(digest[:2], "big") % 10 == 0
                    for item in extract_fim_samples(path):
                        truth = item.pop("ground_truth")
                        if is_eval:
                            item["completion"] = truth
                        target = holdout if is_eval else train
                        target.write(json.dumps(item, ensure_ascii=False) + "\n")
                        counts[is_eval] += 1
        train_path.rename(output / train_path.name)
        eval_path.rename(output / eval_path.name)
    print(f"Sementes: {counts[0]} | Holdout: {counts[1]}")


if __name__ == "__main__":
    main()
