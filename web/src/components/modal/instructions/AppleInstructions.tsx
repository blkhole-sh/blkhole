import { createSignal, Show } from "solid-js";
import { downloadMobileConfig } from "~/lib/api";
import type { Device } from "~/lib/model";
import { isIOS, isMacOS } from "~/lib/utils";
import Instructions from "./Instructions";

interface Props {
	device: Device;
}

export default function AppleInstructions(props: Props) {
	const [downloadFailed, setDownloadFailed] = createSignal(false);
	const handleDownload = async () => {
		setDownloadFailed(false);
		try {
			await downloadMobileConfig(props.device.id);
		} catch {
			setDownloadFailed(true);
		}
	};
	return (
		<>
			<Instructions.Title>
				Download and install this device’s profile to use encrypted DNS at{" "}
				<span class="font-medium tracking-wide">
					{props.device.setupHostname}
				</span>
				.
			</Instructions.Title>
			<button
				type="button"
				onClick={handleDownload}
				class="text-sm text-black font-medium underline tracking-wider hover:text-zinc-600"
			>
				CONFIGURATION PROFILE
			</button>
			<Show when={downloadFailed()}>
				<p class="text-sm text-red-700" role="alert">
					Unable to download the profile. Please try again.
				</p>
			</Show>
			<Instructions>
				<Show when={isIOS(props.device.os)}>
					<li>Tap the downloaded .mobileconfig file</li>
					<li>
						Go to{" "}
						<span class="font-medium tracking-wide">
							Settings → Profile Downloaded
						</span>
					</li>
					<li>
						Tap <span class="font-medium tracking-wide">Install</span> and
						follow the prompts
					</li>
				</Show>
				<Show when={isMacOS(props.device.os)}>
					<li>Open the downloaded .mobileconfig file</li>
					<li>
						Go to{" "}
						<span class="font-medium tracking-wide">
							System Settings → Privacy & Security → Profiles
						</span>
					</li>
					<li>
						Select the profile and click{" "}
						<span class="font-medium tracking-wide">Install</span>
					</li>
				</Show>
			</Instructions>
		</>
	);
}
