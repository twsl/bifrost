// Runtime registry for compiled-in plugins that have no .so path.
//
// OSS registers nothing: the plugins page only shows custom plugins unless an
// edition fills this registry. The twsl build registers its compiled-in plugin
// names in app/twsl/lib/registrations/compiledInPlugins.

const registered = new Set<string>();

/** Registers the compiled-in plugin names that the plugins page should show. */
export function registerCompiledInPlugins(names: string[]): void {
	for (const name of names) {
		registered.add(name);
	}
}

/** Reports whether name is a compiled-in plugin injected by an edition. */
export function isCompiledInPlugin(name: string): boolean {
	return registered.has(name);
}