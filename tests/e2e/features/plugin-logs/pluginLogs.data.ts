const requestPluginLogs = JSON.stringify({
  governance: [
    {
      plugin_name: "governance",
      level: "info",
      message: "virtual key budget check passed",
      timestamp: 1765000000000,
    },
  ],
});

export const PLUGIN_LOGS_RESPONSE = {
  plugins: [
    {
      name: "models-dev-pricing",
      isCustom: false,
      logs: [
        {
          plugin: "models-dev-pricing",
          level: "info",
          message: "models.dev pricing sync: 1 created, 0 updated, 0 removed",
          timestamp: "2026-12-06T10:00:00.000Z",
        },
      ],
    },
    {
      name: "circuit-breaker",
      isCustom: true,
      logs: [
        {
          plugin: "circuit-breaker",
          level: "warn",
          message: "circuit open for azure/gpt-4o",
          timestamp: "2026-12-06T10:00:01.000Z",
        },
      ],
    },
  ],
};

export const LOGS_RESPONSE = {
  logs: [
    {
      id: "req-plugin-logs-1",
      object: "chat.completion",
      timestamp: "2026-12-06T10:00:02.000Z",
      created_at: "2026-12-06T10:00:02.000Z",
      provider: "openai",
      model: "gpt-4o",
      number_of_retries: 0,
      fallback_index: 0,
      status: "success",
      stream: false,
      latency: 120,
      cost: 0,
      app: null,
      user_agent: null,
      input_history: [],
      responses_input_history: [],
      plugin_logs: requestPluginLogs,
    },
  ],
  pagination: { limit: 200, offset: 0, sort_by: "timestamp", order: "desc" },
  stats: {
    total_requests: 1,
    success_rate: 100,
    user_facing_success_rate: 100,
    user_facing_total_requests: 1,
    average_latency: 120,
    total_tokens: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    total_cost: 0,
  },
  has_logs: true,
};
