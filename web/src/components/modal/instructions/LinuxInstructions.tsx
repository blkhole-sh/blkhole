import { Show } from "solid-js";
import type { Device } from "~/lib/model";
import Instructions from "./Instructions";

interface Props {
	device: Device;
	rootCAAvailable: boolean;
}

export default function LinuxInstructions(props: Props) {
	return (
		<>
			<Instructions.Title>
				Set up DNS over TLS with systemd-resolved.
			</Instructions.Title>
			<Instructions>
				<li>
					Before changing DNS, run these two lines in a terminal. They print a{" "}
					<code>DNS=</code> entry with a numeric address and the TLS hostname
					after <code>#</code>.
					<Instructions.Code>{`host='${props.device.setupHostname.replaceAll("'", "'\\''")}'\ngetent ahosts "$host" | awk -v host="$host" '$2 == "STREAM" {print "DNS=" $1 "#" host; exit}'`}</Instructions.Code>
					If nothing is printed, check the hostname with your administrator
					before continuing.
				</li>
				<li>
					Edit <code>/etc/systemd/resolved.conf</code> as root. Under{" "}
					<code>[Resolve]</code>, replace any existing <code>DNS=</code> entry
					with the printed line. In the same section, set:
					<Instructions.Code>{"DNSOverTLS=yes\nDomains=~."}</Instructions.Code>
				</li>
				<li>
					Save the file and restart the resolver. Check the server under{" "}
					<strong>Global</strong> in the status output:
					<Instructions.Code>
						{"sudo systemctl restart systemd-resolved\nresolvectl status"}
					</Instructions.Code>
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
								Firefox uses its own certificate store on Linux: import{" "}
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
							Install it into your distribution’s trust store:
							<Instructions.Code>
								{
									"# Debian / Ubuntu\nsudo cp blkhole-root-ca.cer /usr/local/share/ca-certificates/blkhole-root-ca.crt\nsudo update-ca-certificates"
								}
							</Instructions.Code>
							<Instructions.Code>
								{
									"# Fedora / RHEL\nsudo cp blkhole-root-ca.cer /etc/pki/ca-trust/source/anchors/blkhole-root-ca.crt\nsudo update-ca-trust"
								}
							</Instructions.Code>
							<Instructions.Code>
								{"# Arch\nsudo trust anchor blkhole-root-ca.cer"}
							</Instructions.Code>
						</li>
					</Instructions>
				</div>
			</Show>
		</>
	);
}
