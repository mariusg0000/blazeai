# MCP client for a skill: lists and calls the tools of the server in server.json.
# Usage: client.py tools [<tool>] | client.py call <tool> '<json-object>'|@<file>|-
# tools <tool> prints the full description and input schema of one tool.
# Arguments: inline JSON object, @<file> read from file, - read from stdin.
# Image blocks are saved to temp files and printed as [image saved: <path>].
# The tools action also prints the server name/version and instructions.
# Requires Python >= 3.10 and the official mcp package; failures print one
# error line on stderr and exit 1.

import asyncio
import base64
import json
import os
import sys
import tempfile
import time

import httpx2
from mcp import Client, StdioServerParameters
from mcp.client.streamable_http import streamable_http_client

USAGE = "usage: client.py tools [<tool>] | client.py call <tool> '<json-object>'|@<file>|-"
STDIO_KEYS = {"transport", "command", "args", "env"}
HTTP_KEYS = {"transport", "url", "headers"}
# Image files persist for LLM consumption after this process exits; stale files swept after 1h.
MCP_IMAGE_PREFIX = "blazeai-mcp-image-"
MCP_IMAGE_RETENTION_SECONDS = 3600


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
    if isinstance(prop, dict):
        enum = prop.get("enum")
        if isinstance(enum, list) and enum:
            return "|".join(v if isinstance(v, str) else json.dumps(v) for v in enum)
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


def sweep_stale_images():
    tmpdir = tempfile.gettempdir()
    cutoff = time.time() - MCP_IMAGE_RETENTION_SECONDS
    try:
        names = os.listdir(tmpdir)
    except OSError:
        return
    for name in names:
        if not name.startswith(MCP_IMAGE_PREFIX):
            continue
        path = os.path.join(tmpdir, name)
        try:
            if os.path.getmtime(path) < cutoff:
                os.unlink(path)
        except OSError:
            continue


def content_text(result):
    sweep_stale_images()
    parts = []
    for block in result.content:
        if block.type == "text":
            parts.append(block.text)
        elif block.type == "image":
            suffix = ".png" if block.mime_type == "image/png" else ".jpg" if block.mime_type == "image/jpeg" else ".bin"
            fd, path = tempfile.mkstemp(prefix=MCP_IMAGE_PREFIX, suffix=suffix)
            with os.fdopen(fd, "wb") as f:
                f.write(base64.b64decode(block.data))
            parts.append("[image saved: " + path + "]")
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
            if tool is not None:
                for item in listing.tools:
                    if item.name == tool:
                        print(item.name)
                        if item.description:
                            print(item.description)
                        print("schema: " + json.dumps(item.input_schema or {}, separators=(",", ":")))
                        return 0
                print("error: unknown tool " + tool, file=sys.stderr)
                return 1
            print("server: " + client.server_info.name + " " + client.server_info.version)
            if client.instructions:
                print("instructions:")
                print(client.instructions)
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
    elif len(argv) == 2 and argv[0] == "tools":
        action, tool, arguments = "tools", argv[1], None
    elif len(argv) == 3 and argv[0] == "call":
        action, tool = "call", argv[1]
        raw = argv[2]
        if raw == "-" or raw.startswith("@"):
            try:
                if raw == "-":
                    raw = sys.stdin.read()
                else:
                    with open(raw[1:], encoding="utf-8") as f:
                        raw = f.read()
            except (OSError, ValueError) as exc:
                print("error: " + str(exc), file=sys.stderr)
                return 1
        try:
            arguments = json.loads(raw)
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
