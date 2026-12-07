import type { RotationGroup, RotationMember, RotationRule, RotationRuleFormData } from "@/lib/types/rotationGroups";

export const emptyMember = (): RotationRuleFormData["groups"][number]["members"][number] => ({
	provider: "",
	model: "",
	keyName: "",
	weight: "1",
});

export const emptyGroup = (): RotationRuleFormData["groups"][number] => ({
	name: "",
	strategy: "ordered",
	weight: "1",
	members: [emptyMember()],
});

export function formDefaults(rule: RotationRule | null): RotationRuleFormData {
	if (!rule) {
		return { model: "", strategy: "ordered", groups: [emptyGroup()] };
	}
	return {
		model: rule.model,
		strategy: rule.strategy,
		groups: rule.groups.map((group) => ({
			name: group.name,
			strategy: group.strategy,
			weight: String(group.weight),
			members: group.members.map((member) => ({
				provider: member.provider,
				model: member.model,
				keyName: member.key_name ?? "",
				weight: String(member.weight),
			})),
		})),
	};
}

export function toRequest(data: RotationRuleFormData): RotationRule {
	const groups: RotationGroup[] = data.groups.map((group) => ({
		name: group.name.trim(),
		strategy: group.strategy,
		weight: Number(group.weight) || 0,
		members: group.members.map((member): RotationMember => {
			const key = member.keyName.trim();
			return {
				provider: member.provider,
				model: member.model,
				...(key ? { key_name: key } : {}),
				weight: Number(member.weight) || 0,
			};
		}),
	}));
	return { model: data.model.trim(), strategy: data.strategy, groups };
}