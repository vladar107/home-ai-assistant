// Tool bridge extension written by the Home Agent application for one conversation turn.
// It registers exactly the tools listed in the turn's tools.json and forwards every call to the
// application over the loopback address and bearer token found in the process environment.
// A chat turn with tool groups registers the grouped tools deferred, and a load_tools tool that
// declares a group's tools when the model asks for it. The application writes every text the
// model reads; this extension only decides which one applies.
import { readFileSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

interface BridgeTool {
	name: string;
	description: string;
	parameters: Record<string, unknown>;
	group?: string;
}

interface BridgeGroup {
	name: string;
	loaded: string;
	reloaded: string;
}

interface BridgeLoader {
	name: string;
	description: string;
	parameters: Record<string, unknown>;
	unknown: string;
}

interface BridgeManifest {
	tools: BridgeTool[];
	groups: BridgeGroup[];
	loader: BridgeLoader;
}

interface BridgeResult {
	text: string;
	isError?: boolean;
}

export default function (pi: ExtensionAPI) {
	const url = process.env.HOME_AGENT_TOOL_BRIDGE_URL;
	const token = process.env.HOME_AGENT_TOOL_BRIDGE_TOKEN;
	const toolsPath = process.env.HOME_AGENT_TOOL_BRIDGE_TOOLS;
	if (!url || !token || !toolsPath) {
		throw new Error("tool bridge environment is incomplete");
	}

	// Prompt cache trials (plan 0169). Without either setting no handler is registered, so Pi's
	// payload goes out as built. Only a Codex request carrying Pi's prompt_cache_key is changed;
	// anything else, including a failure here, leaves the payload alone rather than failing the call.
	const cacheRetention = process.env.HOME_AGENT_TOOL_BRIDGE_CACHE_RETENTION;
	const cacheKey = process.env.HOME_AGENT_TOOL_BRIDGE_CACHE_KEY;
	if (cacheRetention || cacheKey) {
		pi.on("before_provider_request", (event, ctx) => {
			try {
				if (ctx.model?.provider !== "openai-codex" || ctx.model?.api !== "openai-codex-responses") {
					return undefined;
				}
				const payload = event.payload;
				if (typeof payload !== "object" || payload === null || Array.isArray(payload)) {
					return undefined;
				}
				if (typeof (payload as Record<string, unknown>).prompt_cache_key !== "string") {
					return undefined;
				}
				return {
					...payload,
					...(cacheKey ? { prompt_cache_key: cacheKey } : {}),
					...(cacheRetention ? { prompt_cache_retention: cacheRetention } : {}),
				};
			} catch {
				return undefined;
			}
		});
	}
	const parsed = JSON.parse(readFileSync(toolsPath, "utf8")) as BridgeTool[] | BridgeManifest;
	// A turn without groups lists its tools alone.
	const manifest: BridgeManifest | undefined = Array.isArray(parsed) ? undefined : parsed;
	const tools = Array.isArray(parsed) ? parsed : parsed.tools;
	for (const tool of tools) {
		pi.registerTool({
			name: tool.name,
			label: tool.name,
			description: tool.description,
			// Pi validates plain JSON Schema objects before execute runs.
			parameters: tool.parameters as any,
			...(tool.group ? { exposure: "deferred" as const } : {}),
			async execute(toolCallId, params, signal) {
				const response = await fetch(url, {
					method: "POST",
					headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
					// The call's id matches what the application learns of it to Pi's events about it.
					body: JSON.stringify({ id: toolCallId, name: tool.name, arguments: params ?? {} }),
					signal,
				});
				if (!response.ok) {
					throw new Error(`tool bridge rejected the call (HTTP ${response.status})`);
				}
				const result = (await response.json()) as BridgeResult;
				if (result.isError) {
					throw new Error(result.text);
				}
				return { content: [{ type: "text", text: result.text }], details: {} };
			},
		});
	}
	if (!manifest || manifest.groups.length === 0) {
		return;
	}

	const members = new Map<string, string[]>();
	for (const tool of tools) {
		if (tool.group) {
			members.set(tool.group, [...(members.get(tool.group) ?? []), tool.name]);
		}
	}
	const deferred = new Set(tools.filter((tool) => tool.group).map((tool) => tool.name));
	const groups = new Map(manifest.groups.map((group) => [group.name, group]));
	const activate = (names: string[]) => {
		pi.setActiveTools([...new Set([...pi.getActiveTools(), ...names])]);
	};

	pi.registerTool({
		name: manifest.loader.name,
		label: manifest.loader.name,
		description: manifest.loader.description,
		parameters: manifest.loader.parameters as any,
		async execute(_toolCallId, params: any) {
			const group = groups.get(params?.group);
			if (!group) {
				throw new Error(manifest.loader.unknown);
			}
			const active = new Set(pi.getActiveTools());
			const missing = (members.get(group.name) ?? []).filter((name) => !active.has(name));
			if (missing.length === 0) {
				return { content: [{ type: "text", text: group.reloaded }], details: {} };
			}
			// Declared from the next model call of this turn; an additive change keeps the cache.
			activate(missing);
			return { content: [{ type: "text", text: group.loaded }], details: {} };
		},
	});

	// Pi starts each process from the direct tools and does not carry loads over, so the groups the
	// session loaded since its last compaction are restored. Only a successful load_tools call
	// counts, because its result is where the model read the group's guidance: a session written
	// before deferral had the tools without that guidance, and gets it by loading the group again.
	// A group comes back whole, with any tools it gained since, such as a collection's write tools
	// after the first one is created.
	// A handler that throws fails the turn, and every later turn of the session with it, so a
	// failed restore restores nothing, which costs only the cache.
	pi.on("session_start", async (_event, ctx: any) => {
		try {
			const branch: any[] = ctx.sessionManager.getBranch();
			const compaction = branch.findLastIndex((entry) => entry.type === "compaction");
			const requested = new Map<string, string>();
			const loaded = new Set<string>();
			for (const entry of branch.slice(compaction + 1)) {
				const message = entry.type === "message" ? entry.message : undefined;
				if (message?.role === "assistant" && Array.isArray(message.content)) {
					for (const block of message.content) {
						if (block?.type === "toolCall" && block.name === manifest.loader.name && typeof block.arguments?.group === "string") {
							requested.set(block.id, block.arguments.group);
						}
					}
				} else if (message?.role === "toolResult" && message.toolName === manifest.loader.name && !message.isError) {
					const group = requested.get(message.toolCallId);
					if (group) loaded.add(group);
				}
			}
			const restore = [...members].filter(([group]) => loaded.has(group)).flatMap(([, names]) => names);
			if (restore.length > 0) {
				activate(restore);
			}
		} catch {
			// Restore nothing; the model loads the groups it needs again.
		}
	});

	// A compaction summary may have dropped a group's guidance, so the model loads it again.
	pi.on("session_compact", async () => {
		try {
			pi.setActiveTools(pi.getActiveTools().filter((name) => !deferred.has(name)));
		} catch {
			// Keeping the loads only keeps guidance the summary may have dropped.
		}
	});
}
