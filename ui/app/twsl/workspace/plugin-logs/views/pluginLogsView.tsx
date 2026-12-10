import { useGetLogsQuery } from "@/lib/store/apis/logsApi";
import type { PluginLogEntry } from "@/lib/types/logs";
import { cn } from "@/lib/utils";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { LOG_LEVEL_BADGE_CLASSES, meetsMinLogLevel, type LogLevel } from "@/lib/utils/logLevel";
import LogLevelTabs from "@/app/workspace/logs/views/logLevelTabs";
import { parsePluginLogs } from "@/app/workspace/logs/views/pluginLogsView.utils";
import { format } from "date-fns";
import { ChevronDown, ChevronRight, RefreshCw } from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { useGetPluginLogsQuery } from "../../../lib/store/apis/pluginLogsApi";

interface DisplayEntry {
	level: string;
	message: string;
	at: Date;
	requestId?: string;
}

interface DisplayGroup {
	name: string;
	isCustom: boolean;
	entries: DisplayEntry[];
}

function slug(name: string): string {
	return name
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, "-")
		.replace(/(^-|-$)/g, "");
}

export default function PluginLogsView() {
	const { t, i18n } = useTranslation("twsl");
	const [minLevel, setMinLevel] = useState<LogLevel>("debug");
	const [search, setSearch] = useState("");
	const [customOnly, setCustomOnly] = useState(false);

	const captured = useGetPluginLogsQuery(undefined, { pollingInterval: 10_000 });
	const requests = useGetLogsQuery({
		filters: { period: "24h" },
		pagination: { limit: 200, offset: 0, sort_by: "timestamp", order: "desc" },
	});

	const capturedGroups = useMemo<DisplayGroup[]>(() => {
		return (captured.data?.plugins ?? []).map((plugin) => ({
			name: plugin.name,
			isCustom: plugin.isCustom,
			entries: plugin.logs.map((line) => ({
				level: line.level,
				message: line.message,
				at: new Date(line.timestamp),
			})),
		}));
	}, [captured.data]);

	const requestGroups = useMemo<DisplayGroup[]>(() => {
		const byPlugin = new Map<string, DisplayEntry[]>();
		for (const row of requests.data?.logs ?? []) {
			if (!row.plugin_logs) continue;
			const parsed = parsePluginLogs(row.plugin_logs);
			if (!parsed) continue;
			for (const [name, entries] of Object.entries(parsed)) {
				const target = byPlugin.get(name) ?? [];
				for (const entry of entries) {
					target.push({
						level: entry.level,
						message: entry.message,
						at: new Date(entry.timestamp),
						requestId: row.id,
					});
				}
				byPlugin.set(name, target);
			}
		}
		return [...byPlugin.entries()].map(([name, entries]) => ({ name, isCustom: false, entries }));
	}, [requests.data]);

	const filterGroups = (groups: DisplayGroup[]): DisplayGroup[] => {
		const needle = search.trim().toLowerCase();
		return groups
			.filter((group) => !customOnly || group.isCustom)
			.map((group) => ({
				...group,
				entries: group.entries.filter(
					(entry) => meetsMinLogLevel(entry.level, minLevel) && (!needle || entry.message.toLowerCase().includes(needle)),
				),
			}))
			.filter((group) => group.entries.length > 0);
	};

	const visibleCaptured = filterGroups(capturedGroups);
	const visibleRequests = filterGroups(requestGroups);
	const isLoading = captured.isLoading || requests.isLoading;
	const isEmpty = visibleCaptured.length === 0 && visibleRequests.length === 0;

	return (
		<div className="flex h-full flex-col gap-4 p-4" data-testid="plugin-logs-page">
			<div className="flex flex-wrap items-start justify-between gap-3">
				<div>
					<h1 className="text-xl font-semibold" data-testid="plugin-logs-title">
						{t("pluginLogs.title")}
					</h1>
					<p className="text-muted-foreground text-sm">{t("pluginLogs.description")}</p>
				</div>
				<Button
					variant="outline"
					size="sm"
					onClick={() => {
						void captured.refetch();
						void requests.refetch();
					}}
					data-testid="plugin-logs-refresh"
				>
					<RefreshCw className="mr-2 h-3.5 w-3.5" />
					{t("pluginLogs.refresh")}
				</Button>
			</div>

			<div className="flex flex-wrap items-center gap-3">
				<LogLevelTabs value={minLevel} onChange={setMinLevel} testId="plugin-logs-page-level-filter" />
				<Input
					value={search}
					onChange={(event) => setSearch(event.target.value)}
					placeholder={t("pluginLogs.searchPlaceholder")}
					className="w-64"
					data-testid="plugin-logs-search"
				/>
				<label className="flex items-center gap-2 text-sm" data-testid="plugin-logs-custom-only">
					<input
						type="checkbox"
						checked={customOnly}
						onChange={(event) => setCustomOnly(event.target.checked)}
						data-testid="plugin-logs-custom-only-input"
					/>
					{t("pluginLogs.customOnly")}
				</label>
			</div>

			{isLoading ? (
				<div className="text-muted-foreground text-sm" data-testid="plugin-logs-loading">
					{t("pluginLogs.loading")}
				</div>
			) : isEmpty ? (
				<div className="text-muted-foreground text-sm" data-testid="plugin-logs-empty">
					{t("pluginLogs.empty")}
				</div>
			) : (
				<div className="custom-scrollbar flex flex-col gap-6 overflow-y-auto">
					<LogSection
						title={t("pluginLogs.captured")}
						groups={visibleCaptured}
						testId="plugin-logs-captured"
						i18nLanguage={i18n.resolvedLanguage}
					/>
					<LogSection
						title={t("pluginLogs.requests")}
						groups={visibleRequests}
						testId="plugin-logs-requests"
						i18nLanguage={i18n.resolvedLanguage}
					/>
				</div>
			)}
		</div>
	);
}

function LogSection({
	title,
	groups,
	testId,
	i18nLanguage,
}: {
	title: string;
	groups: DisplayGroup[];
	testId: string;
	i18nLanguage?: string;
}) {
	return (
		<section data-testid={testId}>
			<h2 className="mb-2 text-sm font-semibold">{title}</h2>
			<div className="flex flex-col gap-2">
				{groups.map((group) => (
					<PluginGroup key={group.name} group={group} prefix={testId} i18nLanguage={i18nLanguage} />
				))}
			</div>
		</section>
	);
}

function PluginGroup({ group, prefix, i18nLanguage }: { group: DisplayGroup; prefix: string; i18nLanguage?: string }) {
	const { t } = useTranslation("twsl");
	const [open, setOpen] = useState(false);
	const testId = `${prefix}-${slug(group.name)}`;
	return (
		<div className="rounded-md border" data-testid={testId}>
			<button
				type="button"
				onClick={() => setOpen(!open)}
				className="hover:bg-muted/50 flex w-full items-center gap-2 px-4 py-2 text-left text-sm"
				data-testid={`${testId}-toggle`}
			>
				{open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
				<span className="font-medium">{group.name}</span>
				{group.isCustom && (
					<span className="rounded bg-violet-100 px-1.5 py-0.5 text-[10px] font-semibold uppercase dark:bg-violet-900 dark:text-violet-200">
						{t("pluginLogs.custom")}
					</span>
				)}
				<span className="text-muted-foreground text-xs tabular-nums">({group.entries.length})</span>
			</button>
			{open && (
				<div className="custom-scrollbar max-h-[320px] overflow-y-auto border-t" data-testid={`${testId}-entries`}>
					{group.entries.map((entry, index) => (
						<div
							key={index}
							className="flex items-start gap-3 border-b px-4 py-1.5 font-mono text-xs last:border-b-0"
							data-testid={`${testId}-entry-${index}`}
						>
							<span className="text-muted-foreground shrink-0">
								{format(entry.at, "HH:mm:ss.SSS", { locale: dateFnsLocale(i18nLanguage) })}
							</span>
							<span
								className={cn(
									"shrink-0 rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase",
									LOG_LEVEL_BADGE_CLASSES[entry.level as LogLevel] || LOG_LEVEL_BADGE_CLASSES.info,
								)}
							>
								{entry.level}
							</span>
							<span className="break-words whitespace-pre-wrap">{entry.message}</span>
							{entry.requestId && <span className="text-muted-foreground shrink-0">#{entry.requestId}</span>}
						</div>
					))}
				</div>
			)}
		</div>
	);
}