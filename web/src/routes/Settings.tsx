import { createResource, createSignal, Show } from "solid-js";
import PageShell from "~/components/layout/PageShell";
import DeleteAccountModal from "~/components/modal/DeleteAccountModal";
import AccountSettings from "~/components/settings/AccountSettings";
import DNSSettings from "~/components/settings/DNSSettings";
import { useAuth } from "~/context/AuthContext";
import { getSettings, updateEmail, updateSettings } from "~/lib/api";
import {
	compose,
	required,
	email as validEmail,
	upstreamDNS as validUpstreamDNS,
} from "~/lib/validate";

export default function Settings() {
	const auth = useAuth();
	const [deleteModalOpen, setDeleteModalOpen] = createSignal(false);
	const isAdmin = () => auth.user()?.isAdmin === true;
	const [settings, { mutate }] = createResource(isAdmin, getSettings);
	const [emailDraft, setEmail] = createSignal<string>();
	const [dnsDraft, setUpstreamDNS] = createSignal<string>();
	const email = () => emailDraft() ?? auth.user()?.email ?? "";
	const upstreamDNS = () => dnsDraft() ?? settings()?.upstreamDns ?? "";
	const emailChanged = () => email().trim() !== (auth.user()?.email ?? "");
	const dnsChanged = () =>
		isAdmin() && upstreamDNS().trim() !== (settings()?.upstreamDns ?? "");
	const [submitted, setSubmitted] = createSignal(false);
	const [saving, setSaving] = createSignal(false);
	const [emailSaveError, setEmailSaveError] = createSignal<string>();
	const [dnsSaveError, setDNSSaveError] = createSignal<string>();
	const version = __APP_VERSION__;
	const revisionMeta = document
		.querySelector('meta[name="blkhole-revision"]')
		?.getAttribute("content");
	const revision =
		revisionMeta && revisionMeta !== "__BLKHOLE_REVISION__"
			? revisionMeta.toUpperCase()
			: null;
	const emailError = () =>
		emailChanged() ? compose(required(), validEmail())(email()) : undefined;
	const upstreamDNSError = () =>
		dnsChanged()
			? compose(required(), validUpstreamDNS)(upstreamDNS())
			: undefined;

	const handleSave = async () => {
		if (saving()) return;
		setSubmitted(true);
		setEmailSaveError(undefined);
		setDNSSaveError(undefined);
		setSaving(true);
		try {
			const sentEmail = email();
			const sentDNS = upstreamDNS();
			await Promise.all([
				emailChanged() &&
					!emailError() &&
					updateEmail(sentEmail.trim())
						.then((updated) => {
							auth.updateUser(updated);
							if (emailDraft() === sentEmail) setEmail(undefined);
						})
						.catch(() =>
							setEmailSaveError("Unable to save email. Please try again."),
						),
				dnsChanged() &&
					!upstreamDNSError() &&
					updateSettings(sentDNS.trim())
						.then((updated) => {
							mutate(updated);
							if (dnsDraft() === sentDNS) setUpstreamDNS(undefined);
						})
						.catch(() =>
							setDNSSaveError("Unable to save DNS settings. Please try again."),
						),
			]);
			if (!emailChanged() && !dnsChanged()) setSubmitted(false);
		} finally {
			setSaving(false);
		}
	};

	return (
		<PageShell
			title="Settings"
			description="Fine-tune your singularity."
			cta={saving() ? "SAVING..." : "SAVE"}
			onCTA={handleSave}
		>
			<div class="flex flex-col flex-1 min-h-0">
				<div class="grid grid-cols-1 lg:grid-cols-2 gap-12 max-w-6xl">
					<AccountSettings
						email={email()}
						onEmailInput={setEmail}
						emailError={
							submitted() ? (emailError() ?? emailSaveError()) : undefined
						}
						onDelete={() => setDeleteModalOpen(true)}
					/>
					<Show when={isAdmin()}>
						<DNSSettings
							upstreamDNS={upstreamDNS()}
							onUpstreamDNSInput={setUpstreamDNS}
							error={
								submitted() ? (upstreamDNSError() ?? dnsSaveError()) : undefined
							}
						/>
					</Show>
				</div>
				<div class="mt-auto -mb-4 pt-8 flex flex-row justify-between border-t border-zinc-200 text-sm tracking-wider text-zinc-400">
					<span>{version ? `VERSION ${version}` : ""}</span>
					<span>{revision}</span>
				</div>
			</div>
			<DeleteAccountModal
				open={deleteModalOpen()}
				onClose={() => setDeleteModalOpen(false)}
			/>
		</PageShell>
	);
}
