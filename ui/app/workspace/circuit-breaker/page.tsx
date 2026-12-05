// Side-effect import: fills the OSS registry with the twsl Circuit Breaker store.
import "@/app/twsl/lib/registrations/circuitBreaker";
import CircuitBreakerView from "@enterprise/components/circuit-breaker/circuitBreakerView";

export default function CircuitBreakerPage() {
	return (
		<div className="no-padding-parent w-full p-4">
			<CircuitBreakerView />
		</div>
	);
}