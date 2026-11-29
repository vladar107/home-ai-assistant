// Runs the real bridge.ts against a fake Pi extension API for the bridge tests. The steps arrive as
// JSON on stdin; the output is one JSON array: what was registered, then one result per step.
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const tools = new Map();
const handlers = new Map();
let active = [];
let sets = 0;
const pi = {
	registerTool: (tool) => tools.set(tool.name, tool),
	getActiveTools: () => [...active],
	setActiveTools: (names) => {
		sets++;
		active = [...names];
	},
	getAllTools: () => [...tools.values()].map((tool) => ({ name: tool.name })),
	on: (event, handler) => handlers.set(event, handler),
};

const { default: bridge } = await import(pathToFileURL(process.argv[2]).href);
bridge(pi);
// Pi starts a process with its direct tools active.
active = [...tools.values()].filter((tool) => tool.exposure !== "deferred").map((tool) => tool.name);
const output = [{ registered: [...tools.values()].map((tool) => ({ name: tool.name, exposure: tool.exposure ?? "" })) }];

for (const step of JSON.parse(readFileSync(0, "utf8"))) {
	const result = {};
	if (step.active) active = step.active;
	sets = 0;
	try {
		if (step.load !== undefined) {
			result.text = (await tools.get("load_tools").execute("load-1", { group: step.load })).content[0].text;
		}
		if (step.branch !== undefined || step.brokenSession) {
			const getBranch = step.brokenSession
				? () => {
						throw new Error("broken session");
					}
				: () => step.branch;
			await handlers.get("session_start")({ reason: "resume" }, { sessionManager: { getBranch } });
		}
		if (step.compact) {
			await handlers.get("session_compact")({ reason: "threshold" });
		}
		if (step.request !== undefined) {
			// As Pi does: the payload goes out unchanged without a handler, or when it returns nothing.
			let payload = step.request.payload;
			const handler = handlers.get("before_provider_request");
			result.handled = handler !== undefined;
			if (handler) {
				const ctx = step.request.brokenContext
					? {
							get model() {
								throw new Error("extension context is stale");
							},
						}
					: { model: step.request.model };
				const replaced = await handler({ type: "before_provider_request", payload }, ctx);
				if (replaced !== undefined) payload = replaced;
			}
			result.payload = JSON.stringify(payload);
		}
	} catch (error) {
		result.error = error.message;
	}
	result.sets = sets;
	result.active = [...active].sort();
	output.push(result);
}
console.log(JSON.stringify(output));
