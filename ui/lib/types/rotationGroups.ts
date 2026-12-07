export type RotationStrategy = "ordered" | "weighted";

export interface RotationMember {
	provider: string;
	model: string;
	key_id?: string;
	key_name?: string;
	weight: number;
}

export interface RotationGroup {
	name: string;
	strategy: RotationStrategy;
	weight: number;
	members: RotationMember[];
}

export interface RotationRule {
	model: string;
	strategy: RotationStrategy;
	groups: RotationGroup[];
}

export interface RotationRulesResponse {
	rules: RotationRule[];
	count: number;
}

export interface RotationRuleFormData {
	model: string;
	strategy: RotationStrategy;
	groups: {
		name: string;
		strategy: RotationStrategy;
		weight: string;
		members: {
			provider: string;
			model: string;
			keyName: string;
			weight: string;
		}[];
	}[];
}