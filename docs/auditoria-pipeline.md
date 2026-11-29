# Inventário do pipeline legado

- `make_seeds.py` coleta arquivos Git da árvore de trabalho, deduplica em memória e separa o holdout pelo hash do arquivo. Normaliza quebras de linha, corta por linhas e guarda o original somente no holdout.
- `distill.py` usa NVIDIA diretamente e integrações opcionais WARP e Playground. Retoma pelo ID, usa flock, fsync por resposta e não persiste finish_reason. Pode usar reasoning_content e remover espaços significativos.
- `bench.py` usa Ollama, mede o primeiro fragmento de texto e estima tokens por caracteres. Não há script de treino, checkpoint ou exportação neural versionado neste checkout.
- `progress.ts` acompanha o JSONL e conserva IDs em memória. `restart`, `reauth` e as unidades de referência systemd operam sobre o legado. O barramento de usuário estava inacessível para consulta no sandbox.
- As unidades apontam para o arquivo de credenciais fora do checkout. As variáveis relevantes ao legado estão em `operacao.md`. As alterações locais preexistentes em distill.py e operacao.md devem ser preservadas.
- A inspeção encontrou 14.218 sementes, 1.580 exemplos de holdout e 1.457 respostas JSONL. Das respostas, 471 têm somente atribuição teacher, 986 também têm model, provider e worker. A referência histórica de 1.445 respostas foi fornecida pelo usuário.
- Sem versão do arquivo e offsets confiáveis nas sementes, o ground truth dessas linhas fica desconhecido. No holdout, completion é o trecho original legado. A ausência de finish_reason impede comprovar encerramento natural.
- A migração escreve exclusivamente em um novo SQLite e o dry-run analisa uma simulação persistente em arquivo temporário, inclusive para detectar duplicatas sem mapas proporcionais ao dataset. O pipeline novo não aciona WARP ou proxy de navegador.
