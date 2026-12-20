import { defineConfig } from "vite";
import solid from "@solidjs/vite-plugin";
import UnoCSS from "unocss/vite";
import { resolve } from "path";
import { compression } from "vite-plugin-compression2";
import { readFileSync } from "fs";

const { version } = JSON.parse(
	readFileSync(resolve(import.meta.dirname, "./package.json"), "utf-8"),
);

export default defineConfig({
	server: {
		proxy: {
			"/api": "http://localhost:8080",
		},
	},
	define: {
		__APP_VERSION__: JSON.stringify(version ?? null),
	},
	plugins: [
		solid(),
		UnoCSS(),
		compression({
			algorithms: ["brotliCompress", "gzip"],
			threshold: 1024,
		}),
	],
	resolve: {
		alias: {
			"~": resolve(import.meta.dirname, "./src"),
		},
	},
	build: {
		outDir: "../static",
		emptyOutDir: true,
		minify: "terser",
		cssMinify: true,
		reportCompressedSize: true,
		terserOptions: {
			compress: {
				drop_console: true,
				drop_debugger: true,
				pure_funcs: ["console.log", "console.info", "console.debug"],
				passes: 3,
				unsafe: true,
				toplevel: true,
			},
		},
		rollupOptions: {
			output: {
				manualChunks(id) {
					if (
						id.includes("node_modules/solid-js") ||
						id.includes("node_modules/@solidjs/")
					) {
						return "vendor";
					}
				},
			},
		},
	},
});
