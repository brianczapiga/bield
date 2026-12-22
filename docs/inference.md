# Local inference

Bield can find the model runners on your machines, such as Ollama, LM Studio, vLLM and llama.cpp's server, list their models on the **Inference** page, and serve all of them at one OpenAI-compatible address, `/v1` on Bield. A client is set up once, with Bield's address and an API token, and picks a model by name. Bield sends each request to a machine that has the model, over the tailnet.

Bield doesn't start, stop or download models. It uses the runners you already run.

## Turning it on

It's off until an admin turns on **Find local model runners** in Settings, under Inference. The setting is for the whole tailnet (`inference.find`). While it's off, the agents ask no port anything, and turning it off drops everything they reported.

Each machine needs [the agent](agent.md), version 1.7.0 or newer. It looks for runners at most every 60 seconds (`INFERENCE_INTERVAL`), so a runner you start shows up within a minute or so. On Windows, `agent.ps1` finds running runners the same way, but not stopped ones, and it can't name a runner's Docker container.

The machine Bield runs on needs an agent too, though Bield measures that machine itself. While finding runners is on, Bield lets an agent enroll there and ignores its metrics. The Inference page says when that machine has no agent, with a button for admins to install one.

[AI usage](coding.md#what-it-sends) says exactly what the agent sends about runners, and `--inference-print` shows it for a machine without sending anything. The agent never sends a process's arguments, its environment, a model's files or a runner's configuration.

## Which runners

The agent asks the usual ports of these runners on `127.0.0.1` (or `::1`), plus any port of a process it knows by name:

Ollama, LM Studio, vLLM, SGLang, llama.cpp's server, llamafile, llama-swap, LocalAI, text-generation-webui, TGI, Jan, KoboldCpp, Xinference, MLX LM, TabbyAPI, Aphrodite, LMDeploy, Docker Model Runner, NVIDIA NIM, MLC LLM and Lemonade.

Another server that answers `GET /v1/models` the way OpenAI's API does shows up as **OpenAI-compatible**. It only asks GETs that change nothing and load no model, and it sends no key. A runner on a port it doesn't look at, under a process name it doesn't know, isn't found.

Ollama and llama.cpp's server have been run for real. The others were worked out from their source code and docs, and [`agent/testdata/inference/README.md`](../agent/testdata/inference/README.md) has what was found for each.

Bield leaves out what looks like a proxy to paid cloud APIs, such as LiteLLM, Open WebUI or AnythingLLM, by the name of its process, service or container. It never sends requests there.

## The Inference page

The page lists each machine's runners and their models: whether each model is loaded or only available, its type, context length, size and quantization. Search, and filter by machine, runner or state. Viewers see the models, but not the ports, processes, services or containers.

Each runner says how Bield reaches it, or why it can't:

| Shown | When |
| --- | --- |
| **served here** | The runner is on the machine Bield runs on. Bield connects to it on `127.0.0.1`. |
| **served over SSH** | Bield has [SSH access](ssh.md) to the machine, and connects to the runner on that machine's `127.0.0.1` through it. |
| **served on the tailnet** | Bield has no SSH access there, and the runner listens on every address, so Bield connects to the machine's tailnet address. |
| **set up SSH for this machine** | The runner listens only on loopback, and Bield has no SSH access to reach it. |
| **it needs its own key** | The runner asks for a key to list its models. Bield doesn't send one. |
| **it isn't running**, **it answers with an error** | Bield sends it nothing until it's back. |

A machine whose agent hasn't reported for 90 seconds drops out of `/v1` until it reports again.

## Using `/v1`

Bield's `/v1` is at the address you open Bield at, such as `https://bield.example.ts.net/v1`, or at your Public URL if you set one. It has:

- `GET /v1/models` and `GET /v1/models/{model}`
- `POST /v1/chat/completions`, `/v1/completions` and `/v1/embeddings`, streamed or not

Make an [API token](cli.md#api-tokens) for each client. A viewer token is enough, since using a model changes nothing in the fleet:

```sh
bield tokens create my-editor --role viewer --days 90
```

Then use it as the API key of any OpenAI client:

```sh
curl https://bield.example.ts.net/v1/chat/completions \
  -H "Authorization: Bearer $BIELD_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"model": "llama3.2:3b", "messages": [{"role": "user", "content": "Hello"}]}'
```

```python
from openai import OpenAI

client = OpenAI(base_url="https://bield.example.ts.net/v1", api_key="bield_...")
reply = client.chat.completions.create(
    model="llama3.2:3b",
    messages=[{"role": "user", "content": "Hello"}],
)
print(reply.choices[0].message.content)
```

A POST to `/v1` needs one of Bield's API tokens. Being signed in to Tailscale isn't enough there, and another API's key is refused. A GET of `/v1/models` also works without a token, for anyone who can view Bield.

### Model names

A model goes by the name its runner gives it, such as `llama3.2:3b` for Ollama, and `GET /v1/models` lists every name. Each entry has a `bield` field with the machines that have it, the runner, whether it's loaded and its type.

When several machines have a model, Bield sends a request to one where it's loaded, then to the runner with the fewest requests under way. To pick the machine, add `@` and its name, as in `llama3.2:3b@desktop`. The machine's name is the one Bield shows, in any case.

If Bield can't reach the runner it picked, it tries another machine with the model once, as long as it hasn't sent the client anything yet. A model no machine has gets a 404 with `model_not_found`, and one Bield can't serve gets a 503 that says why, such as "set up SSH for desktop". Errors come in the shape OpenAI's clients expect.

### What goes where

Bield sends the runner the request body as it came, with only `model` changed to the runner's own name for it. The runner gets no `Authorization` header, cookie or anything else of the client's but `Content-Type` and `Accept`. The client gets the runner's answer as it comes, and a stream is passed on chunk by chunk.

Bield doesn't log or keep prompts or replies. For each request, its log has who sent it, with which token, to which model and machine, and how it ended and how long it took.

## Limits

| Limit | What happens past it |
| --- | --- |
| 16 MiB a request body | 413 |
| 64 MiB of request bodies on their way to runners at once | 429, with `Retry-After: 5` |
| 32 requests under way to one runner | 429 once every runner with the model has 32 |
| 128 requests under way on Bield | 429 |
| 2 minutes to send the request body | 408 |
| 10 minutes with nothing from the runner | 504, or the stream ends |

A request body over 64 KiB is dropped from Bield's memory as soon as its runner has it, so it isn't sent to another machine if that runner then goes away.
