// OSS-build fallback for the Circuit Breaker registration.
//
// The page side-effect-imports this module through @enterprise. It is a no-op
// in OSS builds; the injected twsl folder replaces it with one that registers
// the Circuit Breaker store.
export {};