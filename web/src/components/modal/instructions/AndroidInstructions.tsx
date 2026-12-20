import { Show } from "solid-js";
import type { Device } from "~/lib/model";
import Instructions from "./Instructions";

interface Props {
	device: Device;
	rootCAAvailable: boolean;
}

export default function AndroidInstructions(props: Props) {
	return (
		<>
			<Instructions.Title>
				Configure Private DNS to enable blkhole.
			</Instructions.Title>
			<Instructions>
				<li>
					Go to{" "}
					<span class="font-medium tracking-wide">
						Settings → Network & Internet → Private DNS
					</span>
				</li>
				<li>
					Select{" "}
					<span class="font-medium tracking-wide">
						Private DNS provider hostname
					</span>
				</li>
				<li>
					Enter:{" "}
					<span class="font-medium tracking-wide">
						{props.device.setupHostname}
					</span>
				</li>
				<li>
					Tap <span class="font-medium tracking-wide">Save</span>
				</li>
			</Instructions>
			<Show when={props.rootCAAvailable}>
				<div class="flex flex-col gap-4">
					<Instructions.Title>
						Install the blkhole Root CA so HTTPS block pages display without
						certificate warnings.
					</Instructions.Title>
					<a
						href="/api/ca.cer"
						download="blkhole-root-ca.cer"
						class="self-start text-sm text-black font-medium underline tracking-wider hover:text-zinc-600"
					>
						DOWNLOAD ROOT CA CERTIFICATE
					</a>
					<Instructions
						heading="ROOT CA INSTALLATION"
						note={
							<>
								Firefox for Android ignores user-installed CAs by default: open{" "}
								<strong>Settings → About Firefox</strong>, tap the Firefox logo
								5 times, then enable{" "}
								<strong>
									Secret Settings → Use third party CA certificates
								</strong>
								.
							</>
						}
					>
						<li>Download the Root CA certificate using the link above</li>
						<li>
							Go to{" "}
							<span class="font-medium tracking-wide">
								Settings → Security & privacy → Encryption & credentials →
								Install a certificate → CA certificate
							</span>{" "}
							(or search{" "}
							<span class="font-medium tracking-wide">
								Install a certificate
							</span>{" "}
							in Settings)
						</li>
						<li>
							Tap <span class="font-medium tracking-wide">Install anyway</span>{" "}
							and select <code>blkhole-root-ca.cer</code>
						</li>
					</Instructions>
				</div>
			</Show>
		</>
	);
}
