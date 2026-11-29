# /// script
# requires-python = ">=3.11"
# dependencies = [
#     "openai>=1.50.0",
#     "httpx[socks]>=0.27.0",
# ]
# ///

import asyncio
import fcntl
import json
import os
import random
import shutil
import signal
import subprocess
from itertools import islice, tee
from pathlib import Path
from uuid import uuid4
import httpx
from openai import APIConnectionError, APIError, APITimeoutError, AsyncOpenAI

WARP_PORT = int(os.getenv("WARP_PROXY_PORT", "40000"))
WARP_PROXY = f"socks5h://127.0.0.1:{WARP_PORT}"

# Hibernação por rota ao tomar 429: espera 60s, tenta de novo e dobra a cada novo 429.
HIBERNATE_BASE = float(os.getenv("DISTILL_HIBERNATE_BASE", "60"))
HIBERNATE_MAX = float(os.getenv("DISTILL_HIBERNATE_MAX", "1800"))

# NVIDIA (direct/warp): timeout mais alto porque os modelos podem demorar mais a responder.
# Pode ser sobrescrito com DISTILL_NVIDIA_TIMEOUT (segundos).
NVIDIA_TIMEOUT = float(os.getenv("DISTILL_NVIDIA_TIMEOUT", "300"))
NVIDIA_CONNECT_TIMEOUT = float(os.getenv("DISTILL_NVIDIA_CONNECT_TIMEOUT", "30.0"))

# Max tokens por geração FIM (aumentado para acomodar reasoning + completion)
MAX_TOKENS = int(os.getenv("DISTILL_MAX_TOKENS", "1024"))
KIMI = "moonshotai/kimi-k3.1-pro"
MINIMAX = "minimaxai/minimax-m3.1-flash"


def manage_warp_tunnel(enable: bool) -> bool:
    if not shutil.which("warp-cli"):
        print("[!] warp-cli não encontrado; rotas *_warp serão ignoradas.")
        return False

    try:
        if enable:
            subprocess.run(["warp-cli", "mode", "proxy"], check=True, capture_output=True)
            subprocess.run(["warp-cli", "proxy", "port", str(WARP_PORT)], check=True, capture_output=True)
            subprocess.run(["warp-cli", "connect"], check=True, capture_output=True)
            print(f"[*] Túnel WARP SOCKS5 isolado ativo em 127.0.0.1:{WARP_PORT} (sistema global intacto).")
            return True
        else:
            subprocess.run(["warp-cli", "disconnect"], check=False, capture_output=True)
            print("[*] Túnel WARP desconectado ao encerrar o distill.")
            return False
    except subprocess.CalledProcessError as e:
        print(f"[!] Falha ao configurar warp-cli: {e.stderr.decode().strip()}")
        return False


warp_active = False

clients: dict[str, AsyncOpenAI] = {}
WORKERS: list[tuple[str, str, str, list[str]]] = []


class Playground:
    def __init__(self):
        self.process = None
        self.reader = None
        self.start_lock = asyncio.Lock()
        self.requests: dict[str, asyncio.Future] = {}

    async def read_answers(self, process):
        try:
            while line := await process.stdout.readline():
                reply = json.loads(line)
                request = self.requests.get(reply["id"])
                if request and not request.done():
                    request.set_result(reply.get("answer"))
        finally:
            for request in self.requests.values():
                if not request.done():
                    request.set_result(None)

    async def ask(self, model: str, prompt: str) -> str:
        async with self.start_lock:
            if self.process is None or self.reader.done():
                await self.close()
                self.process = await asyncio.create_subprocess_exec(
                    "bun", str(Path(__file__).with_name("proxy") / "playground" / "cli.ts"), "worker",
                    stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE, limit=2**20,
                )
                self.reader = asyncio.create_task(self.read_answers(self.process))
            process = self.process
        request_id = uuid4().hex
        request = self.requests[request_id] = asyncio.get_running_loop().create_future()
        try:
            process.stdin.write((json.dumps({"id": request_id, "model": model, "prompt": prompt}) + "\n").encode())
            await process.stdin.drain()
            answer = await asyncio.wait_for(request, timeout=240)
            if answer is None:
                raise RuntimeError("O playground não retornou uma resposta.")
            return answer
        finally:
            self.requests.pop(request_id)

    async def close(self):
        if self.process is None:
            return
        self.process.stdin.close()
        try:
            await asyncio.wait_for(self.process.wait(), timeout=5)
        except TimeoutError:
            self.process.terminate()
            await self.process.wait()
        await asyncio.gather(self.reader, return_exceptions=True)


playground = Playground()


def make_direct_http(timeout: float, connect_timeout: float | None = None) -> httpx.AsyncClient:
    return httpx.AsyncClient(
        transport=httpx.AsyncHTTPTransport(local_address="0.0.0.0"),
        timeout=httpx.Timeout(timeout, connect=connect_timeout or NVIDIA_CONNECT_TIMEOUT),
    )


def make_warp_http(timeout: float, connect_timeout: float | None = None) -> httpx.AsyncClient:
    return httpx.AsyncClient(
        proxy=WARP_PROXY,
        timeout=httpx.Timeout(timeout, connect=connect_timeout or NVIDIA_CONNECT_TIMEOUT),
    )


def register_nvidia(client_id: str, api_key: str | None, use_warp: bool):
    if not api_key or (use_warp and not warp_active):
        return
    clients[client_id] = AsyncOpenAI(
        api_key=api_key,
        max_retries=0,
        timeout=NVIDIA_TIMEOUT,
        base_url="https://integrate.api.nvidia.com/v1",
        http_client=make_warp_http(NVIDIA_TIMEOUT, NVIDIA_CONNECT_TIMEOUT) if use_warp else make_direct_http(NVIDIA_TIMEOUT, NVIDIA_CONNECT_TIMEOUT),
    )
    templates = [
        (KIMI, [MINIMAX]),
        (MINIMAX, [KIMI]),
    ]
    for primary, fallbacks in templates:
        WORKERS.append((client_id, "nvidia", primary, fallbacks))


def configure_clients():
    global warp_active
    warp_mode = os.getenv("DISTILL_WARP", "0")  # Desabilitado por padrão (quebra modelos)
    if warp_mode in ("1", "only") and os.getenv("NVIDIA_API_KEY_2"):
        warp_active = manage_warp_tunnel(enable=True)
        if not warp_active:
            raise RuntimeError("Não foi possível ativar a rota via WARP.")
    if warp_mode != "only":
        register_nvidia("nv_direct", os.getenv("NVIDIA_API_KEY"), use_warp=False)
    if warp_active:
        register_nvidia("nv_warp", os.getenv("NVIDIA_API_KEY_2"), use_warp=True)
    if os.getenv("DISTILL_PLAYGROUND") == "1":
        for model in (KIMI, MINIMAX):
            WORKERS.append(("playground", "playground", model, []))
    if not WORKERS:
        raise RuntimeError("Nenhuma rota de destilação habilitada.")


SEEDS_FILE = Path(os.getenv("DISTILL_SEEDS", "seeds.jsonl"))
OUTPUT_FILE = Path(os.getenv("DISTILL_OUTPUT", "dataset_nvidia_distill.jsonl"))

stop_event = asyncio.Event()
file_lock = asyncio.Lock()
sigint_count = 0


def handle_exit():
    global sigint_count
    sigint_count += 1
    if sigint_count == 1:
        print("\n[!] Pausa solicitada. Aguardando requisições em voo...")
        stop_event.set()
    else:
        print("\n[!] Saída forçada.")
        os._exit(1)


async def interruptible_sleep(seconds: float):
    if seconds <= 0 or stop_event.is_set():
        return
    try:
        await asyncio.wait_for(stop_event.wait(), timeout=seconds)
    except asyncio.TimeoutError:
        pass


class RouteHibernation:
    """Estado de hibernação compartilhado por todos os workers de uma rota.

    Em um 429 a rota inteira dorme `delay` segundos; se voltar a tomar 429,
    o próximo sono dobra (60s → 120s → 240s...), com teto configurável.
    """

    def __init__(self, base: float = HIBERNATE_BASE, cap: float = HIBERNATE_MAX):
        self.base = base
        self.cap = cap
        self.delay = base
        self.until = 0.0
        self.lock = asyncio.Lock()

    async def wait(self):
        """Aguarda (interrompível) até a hibernação atual terminar."""
        loop = asyncio.get_running_loop()
        while not stop_event.is_set():
            remaining = self.until - loop.time()
            if remaining <= 0:
                return
            await interruptible_sleep(remaining)

    async def trigger(self) -> tuple[float, float]:
        """Inicia uma hibernação; devolve (espera atual, próximo intervalo)."""
        loop = asyncio.get_running_loop()
        async with self.lock:
            now = loop.time()
            if now < self.until:
                # Outro worker da rota já disparou a hibernação: não dobra de novo.
                return self.until - now, self.delay
            wait = self.delay
            self.until = now + wait
            self.delay = min(self.cap, self.delay * 2)
            return wait, self.delay

    def reset(self):
        """Volta ao intervalo inicial depois de uma resposta bem-sucedida."""
        if asyncio.get_running_loop().time() >= self.until:
            self.delay = self.base


def load_processed_ids() -> set[str]:
    if not OUTPUT_FILE.exists():
        return set()
    processed = set()
    with OUTPUT_FILE.open("r", encoding="utf-8") as f:
        for line in f:
            if line.strip():
                try:
                    processed.add(json.loads(line)["id"])
                except json.JSONDecodeError:
                    continue
    return processed


def clean_code_output(text: str) -> str:
    if "```" in text:
        # Remove blocos markdown se houver
        lines = text.strip("\r\n").splitlines()
        if lines and lines[0].startswith("```"):
            lines = lines[1:]
        if lines and lines[-1].startswith("```"):
            lines = lines[:-1]
        text = "\n".join(lines)
    return text


def build_payload(provider: str, model: str, prompt: str) -> dict:
    payload = {
        "model": model,
        "messages": [
            {
                "role": "system",
                "content": (
                    "Complete the missing code between <|fim_prefix|> and <|fim_suffix|>. "
                    "Output ONLY the middle part. No explanation. No markdown."
                ),
            },
            {"role": "user", "content": prompt},
        ],
        "temperature": 0.15,
        "max_tokens": MAX_TOKENS,
    }

    if provider == "nvidia":
        # Disable thinking for models that support it
        if model == KIMI:
            payload["extra_body"] = {
                "chat_template_kwargs": {"thinking": False, "enable_thinking": False},
            }

    return payload


async def worker(
    name: str,
    start_jitter: float,
    client_id: str,
    provider: str,
    primary_model: str,
    fallbacks: list[str],
    pending,
    out_file,
    hibernation: RouteHibernation | None = None,
):
    client = clients.get(client_id)
    if hibernation is None:
        hibernation = RouteHibernation()
    min_delay = {"nvidia": 0.6}.get(provider, 0.5)
    current_delay = min_delay
    dead_models: set[str] = set()
    consecutive_failures = 0
    cooldown_until = 0.0
    loop = asyncio.get_running_loop()

    await interruptible_sleep(start_jitter)

    item = None
    while not stop_event.is_set():
        if item is None:
            item = next(pending, None)
            if item is None:
                break

        item_id = item["id"]
        candidates = [m for m in [primary_model, *fallbacks] if m not in dead_models]

        succeeded = False
        last_err = None
        retry_item = False

        for active_model in candidates:
            if stop_event.is_set():
                break
            # Se outro worker da rota tomou 429, todos esperam a hibernação acabar.
            await hibernation.wait()
            if stop_event.is_set():
                break
            try:
                payload = build_payload(provider, active_model, item["prompt"])
                if provider == "playground":
                    prompt = "\n\n".join(message["content"] for message in payload["messages"])
                    raw_output = await playground.ask(active_model, prompt)
                else:
                    response = await client.chat.completions.create(**payload)
                    if not response.choices or response.choices[0].finish_reason not in ("stop", "length"):
                        continue
                    choice = response.choices[0]
                    raw_output = choice.message.content or getattr(choice.message, "reasoning_content", "") or ""
                clean_output = clean_code_output(raw_output.strip())

                if clean_output.strip() and not any(marker in clean_output for marker in ("<|fim_", "```")):
                    record = {
                        "id": item_id,
                        "teacher": f"{client_id}:{active_model}",
                        "worker": name,
                        "provider": provider,
                        "model": active_model,
                        "lang": item.get("lang", "ts"),
                        "prompt": item["prompt"],
                        "completion": clean_output,
                    }
                    async with file_lock:
                        out_file.write(json.dumps(record, ensure_ascii=False) + "\n")
                        out_file.flush()
                        os.fsync(out_file.fileno())

                    print(f"[OK] [{name}] ({client_id}) {item_id} | modelo={active_model} | provedor={provider}")
                    succeeded = True
                    current_delay = max(min_delay, current_delay * 0.85)
                    hibernation.reset()
                    break

            except APITimeoutError as e:
                # IMPORTANTE: APITimeoutError herda de APIConnectionError, não de APIError
                last_err = e
                retry_item = True
                print(f"[!] [{name}] ({client_id}) Timeout em {active_model} — aguardando 3s antes do fallback...")
                await interruptible_sleep(3.0)
                continue

            except APIConnectionError as e:
                last_err = e
                retry_item = True
                break

            except APIError as e:
                last_err = e
                status = getattr(e, "status_code", None)
                if status == 429:
                    retry_item = True
                    break
                if status in (401, 403):
                    print(f"[!] [{name}] ({client_id}): autenticação recusada ({status}) — recuando e tentando novamente.")
                    retry_item = True
                    break
                if status == 425:
                    cooldown_until = loop.time() + 1800
                    retry_item = True
                    break
                if status == 404:
                    dead_models.add(active_model)
                    print(f"[!] [{name}] ({client_id}) Modelo {active_model} retornou 404 — alternando fallback...")
                    continue
                if status in (500, 502, 503, 504):
                    retry_item = True
                    continue
                break

            except Exception as e:
                last_err = e
                retry_item = True
                print(f"[!] [{name}] ({client_id}) erro inesperado: {e!r} — retomando.")
                break

        if not candidates:
            print(f"[!] [{name}] ({client_id}) Nenhum modelo ativo — reexplorando em {min_delay:.1f}s...")
            dead_models.clear()
            await interruptible_sleep(min_delay)
            continue

        if succeeded:
            consecutive_failures = 0
            item = None
            await interruptible_sleep(current_delay)
            continue

        status = getattr(last_err, "status_code", None)

        if status == 429:
            wait, next_wait = await hibernation.trigger()
            print(
                f"[ERRO] [{name}] ({client_id}) {item_id}: 429 (rate limit) "
                f"— rota hibernando por {wait:.0f}s (próximo retry: {next_wait:.0f}s)..."
            )
            await hibernation.wait()
            await interruptible_sleep(random.uniform(0.5, 2.5))
            continue

        consecutive_failures += 1

        if consecutive_failures >= 3:
            print(
                f"[!] [{name}] ({client_id}) {consecutive_failures} falhas seguidas — "
                f"recalibrando (ritmo {current_delay:.1f}s → {min_delay:.1f}s, reexplorando modelos)."
            )
            current_delay = min_delay
            consecutive_failures = 0
            dead_models.clear()
        elif status in (401, 403):
            current_delay = min(300.0, max(current_delay * 2, 60.0))
        elif status == 425:
            current_delay = min(300.0, max(current_delay, 60.0))
        elif status in (500, 502, 503, 504) or isinstance(last_err, APITimeoutError):
            current_delay = min(90.0, max(current_delay * 1.8, 15.0))
        else:
            current_delay = min(30.0, current_delay + 4.0)

        if not retry_item:
            item = None

        wait_with_jitter = current_delay + random.uniform(0.5, 2.5)
        wait_with_jitter = max(wait_with_jitter, cooldown_until - loop.time())
        short_err = (status or type(last_err).__name__) if last_err else "resposta inválida"
        retry_note = " (mesma amostra)" if retry_item else ""
        print(
            f"[ERRO] [{name}] ({client_id}) {item_id}: {short_err}{retry_note} "
            f"— ritmo ajustado para {wait_with_jitter:.1f}s..."
        )
        await interruptible_sleep(wait_with_jitter)


def pending_seeds(seeds, seen):
    for line in seeds:
        if line.strip():
            item = json.loads(line)
            if item["id"] not in seen:
                seen.add(item["id"])
                yield item


async def main():
    try:
        if not SEEDS_FILE.exists():
            raise FileNotFoundError(SEEDS_FILE)

        loop = asyncio.get_running_loop()
        for sig in (signal.SIGINT, signal.SIGTERM):
            loop.add_signal_handler(sig, handle_exit)

        with OUTPUT_FILE.open("a+", encoding="utf-8") as out_file, SEEDS_FILE.open(encoding="utf-8") as seeds:
            try:
                fcntl.flock(out_file, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                print(f"[*] Outra instância já está usando {OUTPUT_FILE}. A coleta continua nela.")
                return
            # Se uma interrupção deixou uma linha parcial, isole-a antes de acrescentar.
            out_file.seek(0)
            for last_line in out_file:
                pass
            if out_file.tell() and not last_line.endswith("\n"):
                out_file.write("\n")
                out_file.flush()
                os.fsync(out_file.fileno())

            processed_ids = load_processed_ids()
            pending = pending_seeds(seeds, processed_ids)
            configure_clients()
            routes = list(dict.fromkeys(client_id for client_id, *_ in WORKERS))
            route_pending = {
                route: islice(items, i, None, len(routes))
                for i, (route, items) in enumerate(zip(routes, tee(pending, len(routes))))
            } if "nv_direct" in clients and "nv_warp" in clients else {}
            hibernations = {route: RouteHibernation() for route in routes}
            print(f"[*] Rotas ativas: {routes} ({len(WORKERS)} workers) | IDs concluídos: {len(processed_ids)}")
            tasks = [
                asyncio.create_task(
                    worker(
                        f"W{i+1:02d}",
                        i * 0.6,
                        client_id,
                        provider,
                        primary_model,
                        fallbacks,
                        route_pending.get(client_id, pending),
                        out_file,
                        hibernations[client_id],
                    )
                )
                for i, (client_id, provider, primary_model, fallbacks) in enumerate(WORKERS)
            ]
            await asyncio.gather(*tasks)

        print("[*] Execução encerrada/pausada com segurança.")
    finally:
        await playground.close()
        for c in clients.values():
            await c.close()
        if warp_active:
            manage_warp_tunnel(enable=False)


if __name__ == "__main__":
    asyncio.run(main())
