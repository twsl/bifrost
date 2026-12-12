// twsl build registration for compiled-in plugins. Imported for its side
// effects by the plugins page, so the OSS registry is filled before it renders.
import { registerCompiledInPlugins } from "@/lib/registries/compiledInPlugins";

registerCompiledInPlugins(["opencode-session", "models-dev-pricing"]);