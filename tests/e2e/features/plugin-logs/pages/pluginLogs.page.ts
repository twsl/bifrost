import { Locator, Page } from "@playwright/test";
import { BasePage } from "../../../core/pages/base.page";
import { waitForNetworkIdle } from "../../../core/utils/test-helpers";

/**
 * Page object for the edition's Plugin Logs viewer.
 */
export class PluginLogsPage extends BasePage {
	readonly pageRoot: Locator;
	readonly title: Locator;
	readonly refreshButton: Locator;
	readonly searchInput: Locator;
	readonly customOnlyInput: Locator;
	readonly levelFilter: Locator;
	readonly capturedSection: Locator;
	readonly requestsSection: Locator;
	readonly emptyState: Locator;

	constructor(page: Page) {
		super(page);
		this.pageRoot = page.getByTestId("plugin-logs-page");
		this.title = page.getByTestId("plugin-logs-title");
		this.refreshButton = page.getByTestId("plugin-logs-refresh");
		this.searchInput = page.getByTestId("plugin-logs-search");
		this.customOnlyInput = page.getByTestId("plugin-logs-custom-only-input");
		this.levelFilter = page.getByTestId("plugin-logs-page-level-filter");
		this.capturedSection = page.getByTestId("plugin-logs-captured");
		this.requestsSection = page.getByTestId("plugin-logs-requests");
		this.emptyState = page.getByTestId("plugin-logs-empty");
	}

	async goto(): Promise<void> {
		await this.page.goto("/twsl/workspace/plugin-logs");
		await waitForNetworkIdle(this.page);
		await this.pageRoot.waitFor({ state: "visible", timeout: 10000 });
	}
}
