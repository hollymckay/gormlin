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

# Serverless modes

> Compare Standard, Priority, Fast, Ultra-fast, Flex, and Spot serverless modes on Fireworks Serverless to choose the right tradeoff between cost, latency, and throughput.

Fireworks Serverless offers six modes:

| Mode | Use case | Speed vs Standard | Availability | Price vs Standard |
| - | - | - | - | - |
| **Standard** | General use. The default; no `service_tier` parameter needed. | Baseline | Baseline | Baseline |
| **Priority** | Workloads that require higher reliability during peak traffic. Set `service_tier: "priority"`. | — | Prioritized above Standard and less likely to be load shed (`503`) | Higher |
| **Fast** | Interactive applications that require fast response speeds. Use a Fast `model` ID. | Aims for 100+ tokens per second of generated throughput. Same model and quality. | — | Higher |
| **Ultra-fast** | Highly latency-sensitive applications. Use an Ultra-fast `model` ID. | Aims for 3-6x generation speed (up to 8x for agentic coding tasks). Same model and quality. | — | Higher |
| **Flex** | Cost-sensitive workloads that can tolerate slower speeds. Use a Flex `model` ID. | Slower | — | 50% of Standard |
| **Spot** | Work that doesn't need an immediate answer: evals, data generation, background and batch-style jobs, and routers. Set `service_tier: "spot"`. | Same model and quality as Standard | Best-effort | 50% of Standard |

## Priority tier

Priority tier is for workloads that require higher reliability during peak traffic periods, at a higher price point. Priority tier is prioritized above Standard traffic and is less likely to be load shed (503 server overloaded).

To use priority tier, set `service_tier` to `"priority"`. Supported on OpenAI-compatible chat completions and on the [Anthropic-compatible](https://docs.fireworks.ai/tools-sdks/anthropic-compatibility.md) `messages` API:

```bash theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/models/glm-5p3",
    "service_tier": "priority",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

Priority tier is available on select models. Models and pricing are listed on the [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) page.

## Fast

Fast is a high-speed mode, useful for interactive applications that require fast response speeds, at a higher price point. Fast variants aim for **100+ tokens per second** of generated throughput. It is not a different model and the quality of the model remains the same.

Fast is available for select models. To use Fast, change the `model` ID as listed below.

| Model | `model` ID |
| - | - |
| Kimi K3 Fast | `accounts/fireworks/routers/kimi-k3-fast` |
| GLM 5.3 Fast | `accounts/fireworks/routers/glm-5p3-fast` |

```bash theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/routers/kimi-k3-fast",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

Pricing is listed on the [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) page.

## Ultra-fast

Ultra-fast is a high-speed mode, useful for extreme latency-sensitive applications that require fast response speeds, at a higher price point. Ultra-fast variants aim for **3-6x generation speed (up to 8x for agentic coding tasks)**. Like fast, it is not a different model and the quality of the model remains the same.

Ultra-fast is available for the models listed below. To use Ultra-fast, change the `model` ID as listed below.

| Model | `model` ID |
| - | - |
| DeepSeek V4.1 Flash 1017 | `accounts/fireworks/routers/deepseek-v4p1-flash-1017-ultrafast` |
| Kimi K3.1 Pro (Preview) | `accounts/fireworks/routers/kimi-k3p1-pro-ultrafast` |

Models marked Preview are under active development, may change quickly, and have their own rate limits. See [Serverless rate limits](https://docs.fireworks.ai/serverless/rate-limits.md#models-by-tier).

```bash theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/routers/deepseek-v4p1-flash-1017-ultrafast",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

Pricing is listed on the [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) page.

## Flex

Flex is a lower-cost mode for workloads that can tolerate slower response speeds, billed at 50% off Standard rates. Flex follows the same [Zero Data Retention](https://docs.fireworks.ai/guides/security_compliance/data_handling.md#zero-data-retention) policy as Standard Serverless.

Flex is available for select models. To use Flex, change the `model` ID as listed below.

| Model | `model` ID |
| - | - |
| DeepSeek V4.1 Flash 1017 Flex | `accounts/fireworks/routers/deepseek-v4p1-flash-1017-flex` |
| GLM 5.3 Flex | `accounts/fireworks/routers/glm-5p3-flex` |
| GLM 5.3 Flash Flex | `accounts/fireworks/routers/glm-5p3-flash-flex` |

```bash theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/routers/deepseek-v4p1-flash-1017-flex",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

Pricing is listed on the [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) page.

## Spot

Spot runs the same models through the same API at 50% of the Standard price. Use it for work that doesn't need an immediate answer, such as evals, data generation, background and batch-style jobs, and routers.

Spot is best-effort, with no availability guarantee. Under high load, Spot is served after other traffic, and throughput can drop to zero. Fireworks doesn't fall back to Standard automatically.

To use Spot, set `service_tier` to `"spot"`. Supported on OpenAI-compatible chat completions and completions, and on the [Anthropic-compatible](https://docs.fireworks.ai/tools-sdks/anthropic-compatibility.md) `messages` API:

```bash theme={null}
curl https://api.fireworks.ai/inference/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $FIREWORKS_API_KEY" \
  -d '{
    "model": "accounts/fireworks/models/glm-5p3",
    "service_tier": "spot",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

You can also select Spot with the Spot `model` ID, `accounts/fireworks/models/glm-5p3-spot`, without setting `service_tier`.

Spot is available for [select serverless models](https://docs.fireworks.ai/guides/spot-serverless.md#use-spot), with more serverless models to follow. It's available to Tier 3+ and Enterprise accounts. Pricing is listed on the [Serverless pricing](https://docs.fireworks.ai/serverless/pricing.md) page. For eligibility, rate limits, errors, and a fallback example, see [Spot Serverless](https://docs.fireworks.ai/guides/spot-serverless.md).

## Related

* [Serverless overview](https://docs.fireworks.ai/serverless/overview.md)
* [US-only Serverless](https://docs.fireworks.ai/serverless/us-only-serverless.md)
* [Serverless quickstart](https://docs.fireworks.ai/getting-started/quickstart.md)
* [Text models](https://docs.fireworks.ai/guides/querying-text-models.md)
* [Anthropic compatibility](https://docs.fireworks.ai/tools-sdks/anthropic-compatibility.md) — `service_tier` is supported on both OpenAI-compatible chat completions and the Anthropic `messages` API.
* [Spot Serverless](https://docs.fireworks.ai/guides/spot-serverless.md)
* [Run large, non-urgent workloads on Fireworks](https://docs.fireworks.ai/guides/large-workloads.md)
