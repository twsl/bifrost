export interface PluginLogLine {
	plugin: string;
	level: string;
	message: string;
	timestamp: string;
}

export interface PluginLogGroup {
	name: string;
	isCustom: boolean;
	logs: PluginLogLine[];
}

export interface GetPluginLogsResponse {
	plugins: PluginLogGroup[];
}