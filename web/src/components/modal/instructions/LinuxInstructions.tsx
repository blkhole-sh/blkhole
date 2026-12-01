import type { Device } from "~/lib/model";
import Instructions from "./Instructions";

interface Props {
	device: Device;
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
		</>
	);
}
