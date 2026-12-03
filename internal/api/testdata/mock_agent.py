"""Exercised by TestOpenAISDKMockAgent against the local proxy and provider fixtures."""
import json
import sys
from openai import OpenAI, NotFoundError

client = OpenAI(base_url=sys.argv[1] + "/v1", api_key=sys.argv[2], max_retries=0)
tools = [{"type": "function", "function": {"name": "double", "parameters": {
    "type": "object", "properties": {"n": {"type": "integer"}}, "required": ["n"]
}}}]

for mode, fast in [("true", "false"), ("must", "false"), ("must", "true")]:
    headers = {"X-SLP-Mock-Responses": mode, "X-SLP-Mock-Fast": fast}
    messages = [{"role": "user", "content": "Double 21."}]
    def turn():
        with client.chat.completions.stream(model="openai", messages=messages, tools=tools,
                                            extra_headers=headers) as stream:
            return stream.get_final_completion().choices[0].message
    call = turn().tool_calls[0]
    assert (call.id, call.function.name) == ("call_1", "double")
    result = json.loads(call.function.arguments)["n"] * 2
    messages += [{"role": "assistant", "tool_calls": [call.model_dump(exclude_none=True)]},
                 {"role": "tool", "tool_call_id": call.id, "content": str(result)}]
    assert turn().content == "answer 42"

messages[-1]["content"] = "43"
try:
    turn()
except NotFoundError as exc:
    assert exc.code == "mock_miss"
else:
    raise AssertionError("changed tool result unexpectedly matched")
