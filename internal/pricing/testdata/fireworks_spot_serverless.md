---
agent:
  instructions: Use this search API to find relevant content across this site with keywords or natural-language queries, instead of crawling individual pages. Results are returned in Markdown.
  endpoint: https://docs.fireworks.ai/.well-known/search?q={query}
  method: GET
  documentation: https://developers.cloudflare.com/ai-search/how-to/search-for-agents/
---

> ## Documentation Index
> Fetch the complete documentation index at: https://docs.fireworks.ai/llms.txt
> Use this file to discover all available pages before exploring further.

# Spot Serverless

> Run evals, data generation, and background jobs on GLM 5.3, GLM 5.3 Flash, Kimi K3, Kimi K3.1 Pro, DeepSeek V4.1 Flash, DeepSeek V4.1 Flash 1017, HY4 Flash, Inkling 2 Mini, Muse Spark Open, Nemotron 3 Ultra, Nemotron 3.5 Lightning 30B A3B, Qwen 4 Max, and Ember-1 at 50% of the Standard price with Spot, using the same model and the same API.

> [!NOTE]
>
> Spot is available to **Tier 3+** and Enterprise accounts. An account reaches Tier 3 after spending or adding \$500 in credits (see [Spending tiers](https://docs.fireworks.ai/guides/quotas_usage/account-quotas.md#spending-tiers)). Requests from other accounts return `403`.

Spot runs the same models through the same API at **50% of the Standard price**. It's for work that doesn't need an immediate answer:

* Evals
* Data generation
* Background and batch-style jobs
* Routers

Spot is available for **GLM 5.3**, **GLM 5.3 Flash**, **Kimi K3**, **Kimi K3.1 Pro**, **DeepSeek V4.1 Flash**, **DeepSeek V4.1 Flash 1017**, **HY4 Flash**, **Inkling 2 Mini**, **Muse Spark Open**, **Nemotron 3 Ultra**, **Nemotron 3.5 Lightning 30B A3B**, **Qwen 4 Max**, and **Ember-1**, with more serverless models to follow.

The tradeoff is availability. Spot is best-effort, with no availability guarantee. Under high load, Spot is served after other traffic, and throughput can drop to zero. Fireworks doesn't fall back to Standard automatically, so plan to retry or send the request to Standard yourself (see [Fall back to Standard](#fall-back-to-standard)).

## Pricing

Prices are USD per 1M tokens.

| Model | Mode | Input | Cached input | Output |
| - | - | - | - | - |
| [GLM 5.3](https://app.fireworks.ai/models/fireworks/glm-5p3) | Spot | \$0.70 | \$0.13 | \$2.20 |
| [GLM 5.3](https://app.fireworks.ai/models/fireworks/glm-5p3) | Standard | \$1.40 | \$0.26 | \$4.40 |
| [Kimi K3](https://app.fireworks.ai/models/fireworks/kimi-k3) | Spot | \$1.50 | \$0.15 | \$7.50 |
| [Kimi K3](https://app.fireworks.ai/models/fireworks/kimi-k3) | Standard | \$3.00 | \$0.30 | \$15.00 |
| [DeepSeek V4.1 Flash](https://app.fireworks.ai/models/fireworks/deepseek-v4p1-flash) | Spot | \$0.15 | \$0.003 | \$0.60 |
| [DeepSeek V4.1 Flash](https://app.fireworks.ai/models/fireworks/deepseek-v4p1-flash) | Standard | \$0.30 | \$0.006 | \$1.20 |
| [DeepSeek V4.1 Flash 1017](https://app.fireworks.ai/models/fireworks/deepseek-v4p1-flash-1017) | Spot | \$0.15 | \$0.003 | \$0.60 |
| [DeepSeek V4.1 Flash 1017](https://app.fireworks.ai/models/fireworks/deepseek-v4p1-flash-1017) | Standard | \$0.30 | \$0.006 | \$1.20 |
| [GLM 5.3 Flash](https://app.fireworks.ai/models/fireworks/glm-5p3-flash) | Spot | \$0.075 | \$0.015 | \$0.25 |
| [GLM 5.3 Flash](https://app.fireworks.ai/models/fireworks/glm-5p3-flash) | Standard | \$0.15 | \$0.03 | \$0.50 |
| [Kimi K3.1 Pro](https://app.fireworks.ai/models/fireworks/kimi-k3p1-pro) | Spot | \$1.00 | \$0.10 | \$5.00 |
| [Kimi K3.1 Pro](https://app.fireworks.ai/models/fireworks/kimi-k3p1-pro) | Standard | \$2.00 | \$0.20 | \$10.00 |
| [HY4 Flash](https://app.fireworks.ai/models/fireworks/hy4-flash) | Spot | \$0.035 | \$0.0015 | \$0.1405 |
| [HY4 Flash](https://app.fireworks.ai/models/fireworks/hy4-flash) | Standard | \$0.07 | \$0.003 | \$0.281 |
| [Inkling 2 Mini](https://app.fireworks.ai/models/fireworks/inkling-2-mini) | Spot | \$0.075 | \$0.0075 | \$0.25 |
| [Inkling 2 Mini](https://app.fireworks.ai/models/fireworks/inkling-2-mini) | Standard | \$0.15 | \$0.015 | \$0.50 |
| [Muse Spark Open](https://app.fireworks.ai/models/fireworks/muse-spark-open) | Spot | \$0.625 | \$0.075 | \$2.125 |
| [Muse Spark Open](https://app.fireworks.ai/models/fireworks/muse-spark-open) | Standard | \$1.25 | \$0.15 | \$4.25 |
| [Nemotron 3 Ultra](https://app.fireworks.ai/models/fireworks/nemotron-3-ultra-nvfp4) | Spot | \$0.30 | \$0.06 | \$1.20 |
| [Nemotron 3 Ultra](https://app.fireworks.ai/models/fireworks/nemotron-3-ultra-nvfp4) | Standard | \$0.60 | \$0.12 | \$2.40 |
| [Nemotron 3.5 Lightning 30B A3B](https://app.fireworks.ai/models/fireworks/nemotron-lightning-3p5-30b-a3b) | Spot | \$0.025 | \$0.005 | \$0.10 |
| [Nemotron 3.5 Lightning 30B A3B](https://app.fireworks.ai/models/fireworks/nemotron-lightning-3p5-30b-a3b) | Standard | \$0.05 | \$0.01 | \$0.20 |
| [Qwen 4 Max](https://app.fireworks.ai/models/fireworks/qwen4-max) | Spot | \$0.75 | \$0.0375 | \$2.25 |
| [Qwen 4 Max](https://app.fireworks.ai/models/fireworks/qwen4-max) | Standard | \$1.50 | \$0.075 | \$4.50 |
| [Ember-1](https://app.fireworks.ai/models/fireworks/ember-1) | Spot | \$1.50 | \$0.15 | \$7.50 |
| [Ember-1](https://app.fireworks.ai/models/fireworks/ember-1) | Standard | \$3.00 | \$0.30 | \$15.00 |

See [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) for every mode.

## Use Spot

There are two ways to send a request to Spot. Both use the same API and the same GLM 5.3 model.

| Model | Model ID (with `service_tier: "spot"`) | Spot model ID |
| - | - | - |
| GLM 5.3 | `accounts/fireworks/models/glm-5p3` | `accounts/fireworks/models/glm-5p3-spot` |
| Kimi K3 | `accounts/fireworks/models/kimi-k3` | `accounts/fireworks/routers/kimi-k3-spot` |
| DeepSeek V4.1 Flash | `accounts/fireworks/models/deepseek-v4p1-flash` | `accounts/fireworks/routers/deepseek-v4p1-flash-spot` |
| DeepSeek V4.1 Flash 1017 | `accounts/fireworks/models/deepseek-v4p1-flash-1017` | `accounts/fireworks/routers/deepseek-v4p1-flash-1017-spot` |
| GLM 5.3 Flash | `accounts/fireworks/models/glm-5p3-flash` | `accounts/fireworks/routers/glm-5p3-flash-spot` |
| Kimi K3.1 Pro | `accounts/fireworks/models/kimi-k3p1-pro` | `accounts/fireworks/routers/kimi-k3p1-pro-spot` |
| HY4 Flash | `accounts/fireworks/models/hy4-flash` | `accounts/fireworks/routers/hy4-flash-spot` |
| Inkling 2 Mini | `accounts/fireworks/models/inkling-2-mini` | `accounts/fireworks/routers/inkling-2-mini-spot` |
| Muse Spark Open | `accounts/fireworks/models/muse-spark-open` | `accounts/fireworks/routers/muse-spark-open-spot` |
| Nemotron 3 Ultra | `accounts/fireworks/models/nemotron-3-ultra-nvfp4` | `accounts/fireworks/routers/nemotron-3-ultra-nvfp4-spot` |
| Nemotron 3.5 Lightning 30B A3B | `accounts/fireworks/models/nemotron-lightning-3p5-30b-a3b` | `accounts/fireworks/routers/nemotron-lightning-3p5-30b-a3b-spot` |
| Qwen 4 Max | `accounts/fireworks/models/qwen4-max` | `accounts/fireworks/routers/qwen4-max-spot` |
| Ember-1 | `accounts/fireworks/models/ember-1` | `accounts/fireworks/routers/ember-1-spot` |

On [US-only Serverless](https://docs.fireworks.ai/serverless/us-only-serverless.md) (`us.api.fireworks.ai`):

| Model | Spot model ID |
| - | - |
| Kimi K3.1 Pro | `accounts/fireworks/routers/kimi-k3p1-pro-us-spot` |
| Kimi K3 | `accounts/fireworks/routers/kimi-k3-us-spot` |
| DeepSeek V4.1 Flash | `accounts/fireworks/routers/deepseek-v4p1-flash-us-spot` |
| DeepSeek V4.1 Flash 1017 | `accounts/fireworks/routers/deepseek-v4p1-flash-1017-us-spot` |
| GLM 5.3 | `accounts/fireworks/routers/glm-5p3-us-spot` |
| GLM 5.3 Flash | `accounts/fireworks/routers/glm-5p3-flash-us-spot` |

Flex Spot is Spot on [Flex](https://docs.fireworks.ai/serverless/serverless-modes.md) models, at 50% off the Flex price:

| Model | Spot model ID |
| - | - |
| DeepSeek V4.1 Flash 1017 Flex | `accounts/fireworks/routers/deepseek-v4p1-flash-1017-flex-spot` |
| GLM 5.3 Flex | `accounts/fireworks/routers/glm-5p3-flex-spot` |
| GLM 5.3 Flash Flex | `accounts/fireworks/routers/glm-5p3-flash-flex-spot` |

The examples below use GLM 5.3. For the `service_tier: "spot"` examples, including the [fallback example](#fall-back-to-standard), use the model's Standard model ID from the table. Use the Spot model IDs only with [Use the Spot model ID](#use-the-spot-model-id).

### Set `service_tier` to `"spot"`

Keep the GLM 5.3 model ID, `accounts/fireworks/models/glm-5p3`, and set `service_tier: "spot"`. This works on OpenAI-compatible chat completions and completions, and on the [Anthropic-compatible](https://docs.fireworks.ai/tools-sdks/anthropic-compatibility.md) `messages` API.

```python Python theme={null}
import os
from fireworks import Fireworks

client = Fireworks(api_key=os.environ["FIREWORKS_API_KEY"])

response = client.chat.completions.create(
    model="accounts/fireworks/models/glm-5p3",
    messages=[{"role": "user", "content": "Classify this support ticket: 'My invoice is wrong.'"}],
    extra_body={"service_tier": "spot"},
)
print(response.choices[0].message.content)
```

```bash cURL theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/models/glm-5p3",
    "service_tier": "spot",
    "messages": [{"role": "user", "content": "Classify this support ticket: '\''My invoice is wrong.'\''"}]
  }'
```

### Use the Spot model ID

Set `model` to `accounts/fireworks/models/glm-5p3-spot`. No `service_tier` parameter is needed.

```python Python theme={null}
import os
from fireworks import Fireworks

client = Fireworks(api_key=os.environ["FIREWORKS_API_KEY"])

response = client.chat.completions.create(
    model="accounts/fireworks/models/glm-5p3-spot",
    messages=[{"role": "user", "content": "Classify this support ticket: 'My invoice is wrong.'"}],
)
print(response.choices[0].message.content)
```

```bash cURL theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/models/glm-5p3-spot",
    "messages": [{"role": "user", "content": "Classify this support ticket: '\''My invoice is wrong.'\''"}]
  }'
```

## Rate limits

The Spot limit adjusts with available capacity and can be 0. See [Serverless rate limits](https://docs.fireworks.ai/serverless/rate-limits.md) for how limits work on other modes.

## Errors

| Code | Meaning | What to do |
| - | - | - |
| `403` | Your account isn't eligible for Spot. | Send the request to Standard. Spot is available to Tier 3+ and Enterprise accounts. |
| `429` | Your Spot limit is reached, or Spot capacity is unavailable. When the Spot limit is currently 0, the response includes `Retry-After: 60`. | Honor `Retry-After`, then send the request to Standard yourself. |
| `503` | Spot is temporarily unavailable (for example, during load shedding). | Honor `Retry-After`, then send the request to Standard yourself. |

When Spot capacity is unavailable, requests can return 429 or 503. Treat both as retryable, or send the request to Standard.

## Fall back to Standard

Fireworks doesn't fall back to Standard automatically. If a Spot request returns 429 or 503, you can retry Spot after the Retry-After interval or send the request to Standard instead. Standard pricing and rate limits would apply for the latter.

```python Python theme={null}
import os

from fireworks import APIStatusError, Fireworks

client = Fireworks(api_key=os.environ["FIREWORKS_API_KEY"])

MODEL = "accounts/fireworks/models/glm-5p3"


def complete(messages):
    try:
        return client.chat.completions.create(
            model=MODEL,
            messages=messages,
            extra_body={"service_tier": "spot"},
        )
    except APIStatusError as error:
        if error.status_code not in (429, 503):
            raise
        # Spot returned 429 or 503, so send the request to Standard.
        return client.chat.completions.create(model=MODEL, messages=messages)


response = complete([{"role": "user", "content": "Summarize this eval result in one line."}])
print(response.choices[0].message.content)
```

## Related

* [Serverless Modes](https://docs.fireworks.ai/serverless/serverless-modes.md)
* [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md)
* [Serverless rate limits](https://docs.fireworks.ai/serverless/rate-limits.md)
* [Inference error codes](https://docs.fireworks.ai/guides/inference-error-codes.md)
* [Run large, non-urgent workloads on Fireworks](https://docs.fireworks.ai/guides/large-workloads.md)
