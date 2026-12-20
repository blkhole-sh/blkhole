import { createSignal, Show } from "solid-js";
import PageShell from "~/components/layout/PageShell";
import DeleteAccountModal from "~/components/modal/DeleteAccountModal";
import AccountSettings from "~/components/settings/AccountSettings";
import DNSSettings from "~/components/settings/DNSSettings";
import { useAuth } from "~/context/AuthContext";
import { getSettings, updateAccount, updateSettings } from "~/lib/api";
import { createQuery } from "~/lib/hooks";
import type { User } from "~/lib/model";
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
	const settings = createQuery(isAdmin, getSettings);
	const [emailDraft, setEmail] = createSignal<string>();
	const [timezoneDraft, setTimezone] = createSignal<string>();
	const savedTimezone = () => auth.user()?.timezone || "UTC";
	const timezone = () => timezoneDraft() ?? savedTimezone();
	const timezoneChanged = () => timezone().trim() !== savedTimezone();
	const [dnsDraft, setUpstreamDNS] = createSignal<string>();
	const email = () => emailDraft() ?? auth.user()?.email ?? "";
	const upstreamDNS = () => dnsDraft() ?? settings()?.upstreamDns ?? "";
	const emailChanged = () => email().trim() !== (auth.user()?.email ?? "");
	const dnsChanged = () =>
		isAdmin() && upstreamDNS().trim() !== (settings()?.upstreamDns ?? "");
	const [submitted, setSubmitted] = createSignal(false);
	const [saving, setSaving] = createSignal(false);
	const [emailSaveError, setEmailSaveError] = createSignal<string>();
	const [timezoneSaveError, setTimezoneSaveError] = createSignal<string>();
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
	const timezoneError = () =>
		timezone().trim() ? undefined : "Enter an IANA timezone.";
	const upstreamDNSError = () =>
		dnsChanged()
			? compose(required(), validUpstreamDNS)(upstreamDNS())
			: undefined;

	const handleSave = async () => {
		if (saving()) return;
		setSubmitted(true);
		setEmailSaveError(undefined);
		setTimezoneSaveError(undefined);
		setDNSSaveError(undefined);
		setSaving(true);
		try {
			const changes: Partial<Pick<User, "email" | "timezone">> = {};
			if (emailChanged() && !emailError()) changes.email = email().trim();
			if (timezoneChanged() && !timezoneError())
				changes.timezone = timezone().trim();
			const sentDNS = upstreamDNS();
			await Promise.all([
				(changes.email || changes.timezone) &&
					updateAccount(changes)
						.then((updated) => {
							auth.updateUser(updated);
							if (emailDraft()?.trim() === changes.email) setEmail(undefined);
							if (timezoneDraft()?.trim() === changes.timezone)
								setTimezone(undefined);
						})
						.catch(() => {
							if (changes.email)
								setEmailSaveError("Unable to save email. Please try again.");
							if (changes.timezone)
								setTimezoneSaveError(
									"Unable to save timezone. Check the IANA name and try again.",
								);
						}),
				dnsChanged() &&
					!upstreamDNSError() &&
					updateSettings(sentDNS.trim())
						.then((updated) => {
							settings.mutate(updated);
							if (dnsDraft() === sentDNS) setUpstreamDNS(undefined);
						})
						.catch(() =>
							setDNSSaveError("Unable to save DNS settings. Please try again."),
						),
			]);
			if (!emailChanged() && !timezoneChanged() && !dnsChanged())
				setSubmitted(false);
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
				<div class="grid grid-cols-1 lg:grid-cols-2 gap-8 lg:gap-12 max-w-6xl">
					<AccountSettings
						email={email()}
						onEmailInput={setEmail}
						emailError={
							submitted() ? (emailError() ?? emailSaveError()) : undefined
						}
						timezone={timezone()}
						onTimezoneInput={setTimezone}
						timezoneError={
							submitted() ? (timezoneError() ?? timezoneSaveError()) : undefined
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
				<div class="mt-8 sm:mt-auto sm:-mb-4 pt-4 sm:pt-8 flex flex-wrap gap-2 justify-between border-t border-zinc-200 text-sm tracking-wider text-zinc-400">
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
