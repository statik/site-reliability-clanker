"""Model provider `vertex/<model>` for Gemini on the OpenAI-compatible route of Vertex AI.

Gemini 3 refuses a request that replays a tool call without its thought signature, and the
`openai-api` provider of Inspect does not keep the signature. This provider adds the value
that Google documents for a call whose signature is not available. The endpoint comes from
`VERTEX_BASE_URL` and the access token from `VERTEX_API_KEY`.
"""

from typing import Any, override

from inspect_ai.model import ChatMessage, GenerateConfig, ModelAPI, modelapi
from inspect_ai.model._providers.openai_compatible import OpenAICompatibleAPI
from openai.types.chat import ChatCompletionMessageParam

SKIP_SIGNATURE = "skip_thought_signature_validator"


class VertexAPI(OpenAICompatibleAPI):
    """The OpenAI-compatible API of Vertex AI, with a thought signature on each tool call."""

    def __init__(
        self,
        model_name: str,
        base_url: str | None = None,
        api_key: str | None = None,
        config: GenerateConfig | None = None,
        **model_args: Any,
    ) -> None:
        """Name the service vertex, so that the model name keeps its google/ prefix."""
        super().__init__(
            model_name,
            base_url=base_url,
            api_key=api_key,
            config=config or GenerateConfig(),
            service="vertex",
            **model_args,
        )

    @override
    async def messages_to_openai(
        self, input: list[ChatMessage]
    ) -> list[ChatCompletionMessageParam]:
        messages = await super().messages_to_openai(input)
        for message in messages:
            if message["role"] != "assistant":
                continue
            for call in message.get("tool_calls") or []:
                # Vertex reads extra_content on a tool call, which the OpenAI types lack.
                call["extra_content"] = {  # ty: ignore[invalid-typed-dict-key]
                    "google": {"thought_signature": SKIP_SIGNATURE}
                }
        return messages


@modelapi(name="vertex")
def vertex() -> type[ModelAPI]:
    """Return the provider class, as Inspect expects from a registered provider."""
    return VertexAPI
