# MCP client for a skill: lists and calls the tools of the server in server.json.
# Usage: client.py tools | client.py call <tool> '<json-object>'
# Requires Python >= 3.10 and the official mcp package; failures print one
# error line on stderr and exit 1.

import asyncio
import json
import os
import sys

import httpx2
from mcp import Client, StdioServerParameters
from mcp.client.streamable_http import streamable_http_client

USAGE = "usage: client.py tools | client.py call <tool> '<json-object>'"
STDIO_KEYS = {"transport", "command", "args", "env"}
HTTP_KEYS = {"transport", "url", "headers"}


class ConfigError(Exception):
    pass


def check_str(value, name):
    if not isinstance(value, str):
        raise ConfigError(name + " must be a string")


def check_strs(value, name):
    if not isinstance(value, list) or not all(isinstance(v, str) for v in value):
        raise ConfigError(name + " must be a list of strings")


def check_str_map(value, name):
    if not isinstance(value, dict) or not all(
        isinstance(k, str) and isinstance(v, str) for k, v in value.items()
    ):
        raise ConfigError(name + " must be an object of strings")


def check_config(config):
    if not isinstance(config, dict):
        raise ConfigError("must be a JSON object")
    transport = config.get("transport")
    if transport == "stdio":
        keys, required = STDIO_KEYS, "command"
    elif transport == "http":
        keys, required = HTTP_KEYS, "url"
    else:
        raise ConfigError('transport must be "stdio" or "http"')
    for key in config:
        if key not in keys:
            raise ConfigError("unknown key " + repr(key))
    if required not in config:
        raise ConfigError("missing " + required)
    if transport == "stdio":
        check_str(config["command"], "command")
        check_strs(config.get("args", []), "args")
        check_str_map(config.get("env", {}), "env")
    else:
        check_str(config["url"], "url")
        check_str_map(config.get("headers", {}), "headers")
    return config


def load_config():
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "server.json")
    try:
        with open(path, encoding="utf-8") as f:
            config = json.load(f)
    except (OSError, ValueError) as exc:
        raise ConfigError(str(exc))
    return check_config(config)


def open_client(config):
    if config["transport"] == "stdio":
        env = dict(os.environ)
        env.update(config.get("env", {}))
        return Client(
            StdioServerParameters(
                command=config["command"], args=config.get("args", []), env=env
            )
        )
    http_client = httpx2.AsyncClient(
        headers=config.get("headers", {}),
        timeout=httpx2.Timeout(30.0, read=300.0),
    )
    return Client(streamable_http_client(config["url"], http_client=http_client))


def type_of(prop):
    kind = prop.get("type") if isinstance(prop, dict) else None
    if isinstance(kind, list):
        return "|".join(str(k) for k in kind) or "any"
    if isinstance(kind, str):
        return kind
    return "any"


def tool_line(tool):
    schema = tool.input_schema or {}
    properties = schema.get("properties") or {}
    required = set(schema.get("required") or [])
    args = [
        name + ("" if name in required else "?") + ": " + type_of(prop)
        for name, prop in properties.items()
    ]
    line = tool.name + "(" + ", ".join(args) + ")"
    first = ((tool.description or "").strip().splitlines() or [""])[0]
    return line + " — " + first if first else line


def content_text(result):
    parts = []
    for block in result.content:
        if block.type == "text":
            parts.append(block.text)
        else:
            parts.append("[" + block.type + " content omitted]")
    return parts


def render_result(result):
    if result.is_error:
        parts = content_text(result) or ["tool returned an error"]
        print("error: " + "\n".join(parts), file=sys.stderr)
        return 1
    if result.content:
        print("\n".join(content_text(result)))
    elif result.structured_content is not None:
        print(json.dumps(result.structured_content, separators=(",", ":")))
    return 0


async def run(config, action, tool, arguments):
    async with open_client(config) as client:
        if action == "tools":
            listing = await client.list_tools()
            for item in listing.tools:
                print(tool_line(item))
            return 0
        return render_result(await client.call_tool(tool, arguments))


def error_text(exc):
    # Unwrap exception groups (anyio task groups) to the first leaf error.
    while isinstance(getattr(exc, "exceptions", None), (list, tuple)) and exc.exceptions:
        exc = exc.exceptions[0]
    return " ".join(str(exc).split()) or type(exc).__name__


def main(argv):
    if argv == ["tools"]:
        action, tool, arguments = "tools", None, None
    elif len(argv) == 3 and argv[0] == "call":
        action, tool = "call", argv[1]
        try:
            arguments = json.loads(argv[2])
        except ValueError:
            arguments = None
        if not isinstance(arguments, dict):
            print("error: arguments must be a JSON object", file=sys.stderr)
            return 1
    else:
        print(USAGE, file=sys.stderr)
        return 2
    try:
        config = load_config()
    except ConfigError as exc:
        print("error: server.json: " + str(exc), file=sys.stderr)
        return 1
    try:
        return asyncio.run(run(config, action, tool, arguments))
    except Exception as exc:
        print("error: " + error_text(exc), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
