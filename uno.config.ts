import { defineConfig, presetWind4 } from "unocss";

function sortInnermostDeclarations(css: string): string {
	return css.replace(/\{([^{}]*)\}/g, (match, body: string) => {
		const decls = body
			.split(";")
			.map((d) => d.trim())
			.filter(Boolean);
		if (decls.length < 2) return match;
		return `{${decls.sort().join(";")}}`;
	});
}

function deterministicThemeOrder(preset: ReturnType<typeof presetWind4>) {
	for (const layer of ["theme", "properties"]) {
		const preflight = preset.preflights?.find((p) => p.layer === layer);
		if (!preflight) continue;
		const original = preflight.getCSS.bind(preflight);
		preflight.getCSS = async (ctx) => {
			const css = await original(ctx);
			return css ? sortInnermostDeclarations(css) : css;
		};
	}
	return preset;
}

export default defineConfig({
	content: {
		filesystem: ["internal/views/templates/**/*.html"],
	},
	presets: [
		deterministicThemeOrder(
			presetWind4({
				preflights: {
					reset: true,
				},
			}),
		),
	],
	preflights: [
		{
			getCSS: () => `body { font-family: "Geist", sans-serif; }`,
		},
	],
	shortcuts: {
		"font-sans": "font-[Geist,sans-serif]",
		"font-display": "font-[Hedvig_Letters_Serif,serif]",
	},
});
