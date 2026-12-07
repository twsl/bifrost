import { Waypoints } from "lucide-react";
import { useTranslation } from "react-i18next";
import ContactUsView from "../views/contactUsView";

/** OSS fallback for the edition-only virtual provider editor. */
export default function RotationGroupsView() {
	const { t } = useTranslation("models");
	return (
		<div className="h-full w-full">
			<ContactUsView
				className="mx-auto min-h-[80vh]"
				icon={<Waypoints className="h-[5.5rem] w-[5.5rem]" strokeWidth={1} />}
				title={t("routing.virtualProvidersUnlockTitle")}
				description={t("routing.virtualProvidersUnlockDescription")}
				readmeLink="https://docs.getbifrost.ai/enterprise/routing-rules"
			/>
		</div>
	);
}