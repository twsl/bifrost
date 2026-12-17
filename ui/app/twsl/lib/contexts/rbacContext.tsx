import { createContext, useContext } from "react";

// RBAC Resource Names (must match backend definitions)
export enum RbacResource {
	GuardrailsConfig = "GuardrailsConfig",
	GuardrailsProviders = "GuardrailsProviders",
	GuardrailRules = "GuardrailRules",
	UserProvisioning = "UserProvisioning",
	Cluster = "Cluster",
	Settings = "Settings",
	Users = "Users",
	Logs = "Logs",
	Observability = "Observability",
	Dashboard = "Dashboard",
	VirtualKeys = "VirtualKeys",
	ModelProvider = "ModelProvider",
	Plugins = "Plugins",
	MCPGateway = "MCPGateway",
	AgentGateway = "AgentGateway",
	AgentLogs = "AgentLogs",
	Relays = "Relays",
	RelayLogs = "RelayLogs",
	MCPToolGroups = "MCPToolGroups",
	VirtualMCPs = "VirtualMCPs",
	MCPLogs = "MCPLogs",
	AdaptiveRouter = "AdaptiveRouter",
	AuditLogs = "AuditLogs",
	Customers = "Customers",
	BusinessUnits = "BusinessUnits",
	Teams = "Teams",
	RBAC = "RBAC",
	Governance = "Governance",
	RoutingRules = "RoutingRules",
	Routers = "Routers",
	PromptRepository = "PromptRepository",
	PromptDeploymentStrategy = "PromptDeploymentStrategy",
	AccessProfiles = "AccessProfiles",
	Projects = "Projects",
	APIKeys = "APIKeys",
	Inference = "Inference",
	Metrics = "Metrics",
	FeatureFlags = "FeatureFlags",
	CircuitBreaker = "CircuitBreaker",
	Devices = "Devices",
	Inventory = "Inventory",
	EdgeConfig = "EdgeConfig",
	SkillsRepository = "SkillsRepository",
	Notifications = "Notifications",
	Warp = "Warp",
	WarpSession = "WarpSession",
	BackgroundJobs = "BackgroundJobs",
	Alerting = "Alerting",
	Datasheet = "Datasheet",
	FinOps = "FinOps",
}

// RBAC Operation Names (must match backend definitions)
export enum RbacOperation {
	Read = "Read",
	View = "View",
	Create = "Create",
	Update = "Update",
	Delete = "Delete",
	Reveal = "Reveal",
	Download = "Download",
	CreateStandalone = "CreateStandalone",
	ViewAs = "ViewAs",
}

interface RbacContextType {
	isAllowed: (resource: RbacResource, operation: RbacOperation) => boolean;
	permissions: Record<string, Record<string, boolean>>;
	isLoading: boolean;
	refetch: () => void;
}

type RbacRules = Partial<Record<RbacResource, readonly (RbacOperation | "*")[]>>;

// Allowed unless a rule says otherwise. `disabled` hides a resource/operation;
// `enabled` re-enables one (e.g. an exception to a disabled "*" rule). A key
// listed in neither stays enabled, so one entry never hides the other pages.
const enabled: RbacRules = {
	[RbacResource.CircuitBreaker]: ["*"],
};

// OSS edition disables resources reserved for enterprise pages. Login has no
// RBAC resource, and CircuitBreaker is explicitly enabled above.
const disabled: RbacRules = {
	[RbacResource.AccessProfiles]: ["*"],
	[RbacResource.AdaptiveRouter]: ["*"],
	[RbacResource.APIKeys]: ["*"],
	[RbacResource.Alerting]: ["*"],
	[RbacResource.AuditLogs]: ["*"],
	[RbacResource.BusinessUnits]: ["*"],
	[RbacResource.Cluster]: ["*"],
	[RbacResource.Devices]: ["*"],
	[RbacResource.EdgeConfig]: ["*"],
	[RbacResource.FinOps]: ["*"],
	[RbacResource.GuardrailsConfig]: ["*"],
	[RbacResource.GuardrailsProviders]: ["*"],
	[RbacResource.Inventory]: ["*"],
	[RbacResource.Projects]: ["*"],
	[RbacResource.RBAC]: ["*"],
	[RbacResource.UserProvisioning]: ["*"],
	[RbacResource.Users]: ["*"],
};

const matches = (rules: RbacRules, resource: RbacResource, operation: RbacOperation): boolean =>
	rules[resource]?.some((candidate) => candidate === "*" || candidate === operation) ?? false;

const isAllowed = (resource: RbacResource, operation: RbacOperation): boolean => {
	if (matches(enabled, resource, operation)) return true;
	if (matches(disabled, resource, operation)) return false;
	return true;
};

const editionContext: RbacContextType = {
	isAllowed,
	permissions: {},
	isLoading: false,
	refetch: () => {},
};

const RbacContext = createContext<RbacContextType | null>(null);

export function RbacProvider({ children }: { children: React.ReactNode }) {
	return <RbacContext.Provider value={editionContext}>{children}</RbacContext.Provider>;
}

export function useRbac(resource: RbacResource, operation: RbacOperation): boolean {
	return isAllowed(resource, operation);
}

export function useRbacContext() {
	const context = useContext(RbacContext);
	return context ?? editionContext;
}
