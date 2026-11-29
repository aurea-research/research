"""Reference tokenization and completion-only labels for Qwen2.5-Coder Base."""

import argparse
import json
import sys

PREFIX = "<|fim_prefix|>"
SUFFIX = "<|fim_suffix|>"
MIDDLE = "<|fim_middle|>"
MODEL = "Qwen/Qwen2.5-Coder-1.5B"
REVISION = "df3ce67c0e24480f20468b6ef2894622d69eb73b"
CONTROL = (PREFIX, SUFFIX, MIDDLE, "<|fim_pad|>", "<|file_sep|>", "<|repo_name|>")


def verify(tokenizer):
    for marker in (PREFIX, SUFFIX, MIDDLE):
        ids = tokenizer.encode(marker, add_special_tokens=False)
        if len(ids) != 1 or tokenizer.get_added_vocab().get(marker) != ids[0]:
            raise ValueError("Tokenizer does not expose native FIM markers")
    if tokenizer.eos_token_id is None or tokenizer.encode(tokenizer.eos_token, add_special_tokens=False) != [tokenizer.eos_token_id]:
        raise ValueError("Tokenizer has no EOS")


def prompt(prefix, suffix):
    return PREFIX + prefix + SUFFIX + suffix + MIDDLE


def prepare(tokenizer, prefix, suffix, completion, budget, limit=2048):
    middle = tokenizer.encode(completion, add_special_tokens=False)
    if not middle or len(middle) > budget or len(middle) + 4 > limit:
        return None
    left = tokenizer(prefix, add_special_tokens=False, return_offsets_mapping=True).offset_mapping
    right = tokenizer(suffix, add_special_tokens=False, return_offsets_mapping=True).offset_mapping
    available = limit - len(middle) - 4
    left_count = min(len(left), (available * 2 + 2) // 3)
    right_count = min(len(right), available - left_count)
    left_count = min(len(left), available - right_count)
    while True:
        p = prefix[left[-left_count][0]:] if left_count else ""
        s = suffix[:right[right_count - 1][1]] if right_count else ""
        ids = tokenizer.encode(prompt(p, s), add_special_tokens=False)
        total = len(ids) + len(middle) + 1
        if total <= limit:
            features(tokenizer, p, s, completion, True, limit)
            return {"prefix": p, "suffix": s, "tokens": total}
        if left_count >= 2 * right_count and left_count:
            left_count -= 1
        elif right_count:
            right_count -= 1
        else:
            return None


def features(tokenizer, prefix, suffix, completion, natural_end, limit=2048):
    context = tokenizer.encode(prompt(prefix, suffix), add_special_tokens=False)
    target = tokenizer.encode(completion, add_special_tokens=False)
    entire = tokenizer.encode(prompt(prefix, suffix) + completion, add_special_tokens=False)
    if not target or entire != context + target:
        raise ValueError("FIM token boundary mismatch")
    if tokenizer.decode(target, clean_up_tokenization_spaces=False) != completion:
        raise ValueError("Completion failed tokenizer round trip")
    reserved = set(tokenizer.all_special_ids) | {tokenizer.get_added_vocab().get(marker) for marker in CONTROL}
    if any(i in reserved for i in target):
        raise ValueError("Completion contains special tokens")
    if natural_end:
        target.append(tokenizer.eos_token_id)
    if len(context) + len(target) > limit:
        raise ValueError("Sequence exceeds token limit")
    return {"input_ids": context + target, "labels": [-100] * len(context) + target}


def main():
    from transformers import AutoTokenizer

    parser = argparse.ArgumentParser()
    parser.add_argument("--revision", required=True)
    args = parser.parse_args()
    tokenizer = AutoTokenizer.from_pretrained(MODEL, revision=args.revision)
    verify(tokenizer)
    for line in sys.stdin:
        item = json.loads(line)
        result = prepare(tokenizer, item["prefix"], item["suffix"], item["completion"], item["budget"])
        print(json.dumps(result, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    main()
