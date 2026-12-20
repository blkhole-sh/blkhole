import { Show } from "solid-js";
import type { Device } from "~/lib/model";
import Instructions from "./Instructions";

interface Props {
	device: Device;
	rootCAAvailable: boolean;
}

export default function WindowsInstructions(props: Props) {
	return (
		<>
			<Instructions.Title>
				Set up DNS over HTTPS in Windows 11.
			</Instructions.Title>
			<Instructions>
				<li>
					Before changing DNS, open PowerShell and look up the IPv4 address of
					your DNS server:
					<Instructions.Code>{`Resolve-DnsName -Name '${props.device.setupHostname.replaceAll("'", "''")}' -Type A -DnsOnly`}</Instructions.Code>
				</li>
				<li>
					Copy one numeric <strong>IPAddress</strong> from an A record. If there
					is no A record, run the command with <code>-Type AAAA</code> instead
					and copy an IPv6 address from an AAAA record. If neither exists, ask
					your administrator before continuing.
				</li>
				<li>
					In <strong>Settings → Network &amp; internet</strong>, open the
					properties of your connected Wi-Fi or Ethernet network. Next to{" "}
					<strong>DNS server assignment</strong>, select{" "}
					<strong>Edit → Manual</strong>.
				</li>
				<li>
					Turn on <strong>IPv4</strong> (or <strong>IPv6</strong> for an AAAA
					record). Paste the numeric address into <strong>Preferred DNS</strong>
					. Leave Alternate DNS blank.
				</li>
				<li>
					Set <strong>DNS over HTTPS</strong> to{" "}
					<strong>On (manual template)</strong>. In{" "}
					<strong>DNS over HTTPS template</strong>, paste:
					<Instructions.Code>{`https://${props.device.setupHostname}/dns-query`}</Instructions.Code>
				</li>
				<li>
					Set <strong>Fallback to plaintext</strong> to <strong>Off</strong>,
					then select <strong>Save</strong>.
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
								Firefox uses the Windows root store when{" "}
								<code>security.enterprise_roots.enabled</code> is enabled in{" "}
								<code>about:config</code>; otherwise import{" "}
								<code>blkhole-root-ca.cer</code> under{" "}
								<strong>
									Settings → Privacy &amp; Security → Certificates → View
									Certificates → Authorities
								</strong>
								.
							</>
						}
					>
						<li>Download the Root CA certificate using the link above.</li>
						<li>
							Open <code>blkhole-root-ca.cer</code> and click{" "}
							<strong>Install Certificate</strong>.
						</li>
						<li>
							Choose <strong>Local Machine</strong> (or{" "}
							<strong>Current User</strong>), select{" "}
							<strong>Place all certificates in the following store</strong>,
							click <strong>Browse</strong>, and select{" "}
							<strong>Trusted Root Certification Authorities</strong>.
						</li>
						<li>
							Finish the wizard and confirm the security prompt to trust the
							certificate.
						</li>
					</Instructions>
				</div>
			</Show>
		</>
	);
}
