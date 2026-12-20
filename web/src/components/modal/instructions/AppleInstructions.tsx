import { createSignal, Show } from "solid-js";
import { downloadMobileConfig } from "~/lib/api";
import type { Device } from "~/lib/model";
import { isIOS, isMacOS } from "~/lib/utils";
import Instructions from "./Instructions";

interface Props {
	device: Device;
	rootCAAvailable: boolean;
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
	const rootCANote = () => {
		if (!props.rootCAAvailable) return undefined;
		if (isMacOS(props.device.os)) {
			return (
				<>
					Firefox and Firefox-based browsers use the macOS trust store when{" "}
					<code>security.enterprise_roots.enabled</code> is enabled in{" "}
					<code>about:config</code>; otherwise download{" "}
					<a
						href="/api/ca.cer"
						download="blkhole-root-ca.cer"
						class="underline hover:text-zinc-700"
					>
						blkhole-root-ca.cer
					</a>{" "}
					and import it under{" "}
					<strong>
						Settings → Privacy &amp; Security → Certificates → View Certificates
						→ Authorities
					</strong>
					.
				</>
			);
		}
		if (isIOS(props.device.os)) {
			return "If a browser still shows a certificate warning after enabling full trust, force-close and reopen it so it reloads the updated trust store.";
		}
		return undefined;
	};
	return (
		<>
			<Instructions.Title>
				Download and install this device’s profile to configure encrypted DNS at{" "}
				<span class="font-medium tracking-wide">
					{props.device.setupHostname}
				</span>
				<Show when={props.rootCAAvailable} fallback=".">
					{" "}
					and install the blkhole Root CA.
				</Show>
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
			<Instructions note={rootCANote()}>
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
					<Show when={props.rootCAAvailable}>
						<li>
							Enable full trust for the Root CA: go to{" "}
							<span class="font-medium tracking-wide">
								Settings → General → About → Certificate Trust Settings
							</span>{" "}
							and enable full trust for{" "}
							<span class="font-medium tracking-wide">blkhole Root CA</span>
						</li>
					</Show>
				</Show>
				<Show when={isMacOS(props.device.os)}>
					<li>Open the downloaded .mobileconfig file</li>
					<li>
						Go to{" "}
						<span class="font-medium tracking-wide">
							System Settings → General → Device Management
						</span>{" "}
						(or{" "}
						<span class="font-medium tracking-wide">
							Privacy &amp; Security → Profiles
						</span>{" "}
						on older macOS)
					</li>
					<li>
						Select the profile and click{" "}
						<span class="font-medium tracking-wide">Install</span>
					</li>
					<Show when={props.rootCAAvailable}>
						<li>
							Trust the Root CA: open{" "}
							<span class="font-medium tracking-wide">Keychain Access</span>,
							select the <span class="font-medium tracking-wide">System</span>{" "}
							keychain, double-click{" "}
							<span class="font-medium tracking-wide">blkhole Root CA</span>,
							expand <span class="font-medium tracking-wide">Trust</span>, set{" "}
							<span class="font-medium tracking-wide">
								Secure Sockets Layer (SSL)
							</span>{" "}
							(or{" "}
							<span class="font-medium tracking-wide">
								When using this certificate
							</span>
							) to <span class="font-medium tracking-wide">Always Trust</span>,
							then close the window to save
						</li>
					</Show>
				</Show>
			</Instructions>
		</>
	);
}
