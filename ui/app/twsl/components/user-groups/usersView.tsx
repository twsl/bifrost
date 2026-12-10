import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
	AlertDialog,
	AlertDialogAction,
	AlertDialogCancel,
	AlertDialogContent,
	AlertDialogDescription,
	AlertDialogFooter,
	AlertDialogHeader,
	AlertDialogTitle,
	AlertDialogTrigger,
} from "@/components/ui/alertDialog";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getErrorMessage } from "@/lib/store";
import { useDeleteSSOUserMutation, useListSSOUsersQuery, useUpdateSSOUserMutation } from "@/app/twsl/lib/store/apis/ssoApi";
import type { SSOUser } from "@/app/twsl/lib/types/sso";
import { Loader2, Trash2, UserRound } from "lucide-react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

function formatDate(value?: string): string {
	if (!value) return "—";
	const date = new Date(value);
	return Number.isNaN(date.getTime()) ? "—" : date.toLocaleString();
}

export function UsersView() {
	const { t } = useTranslation("twsl");
	const { data, isLoading, error } = useListSSOUsersQuery();
	const [updateUser, { isLoading: isUpdating }] = useUpdateSSOUserMutation();
	const [deleteUser, { isLoading: isDeleting }] = useDeleteSSOUserMutation();

	const users = data?.users ?? [];

	const changeRole = async (user: SSOUser, role: string) => {
		try {
			await updateUser({ id: user.id, role }).unwrap();
			toast.success(t("users.roleUpdated", { name: user.email || user.username || user.subject }));
		} catch (err) {
			toast.error(t("users.updateFailed", { message: getErrorMessage(err) }));
		}
	};

	const toggleActive = async (user: SSOUser) => {
		try {
			await updateUser({ id: user.id, active: !user.active }).unwrap();
			toast.success(user.active ? t("users.deactivated") : t("users.reactivated"));
		} catch (err) {
			toast.error(t("users.updateFailed", { message: getErrorMessage(err) }));
		}
	};

	const remove = async (user: SSOUser) => {
		try {
			await deleteUser(user.id).unwrap();
			toast.success(t("users.deleted"));
		} catch (err) {
			toast.error(t("users.deleteFailed", { message: getErrorMessage(err) }));
		}
	};

	return (
		<div className="mx-auto w-full space-y-4" data-testid="users-view">
			<div className="flex flex-wrap items-start justify-between gap-3">
				<div>
					<h2 className="text-lg font-semibold">{t("users.title")}</h2>
					<p className="text-muted-foreground text-sm">{t("users.description")}</p>
				</div>
			</div>

			{error ? (
				<div className="border-destructive/40 bg-destructive/5 text-destructive rounded-sm border p-4 text-sm">
					{t("users.loadFailed", { message: getErrorMessage(error) })}
				</div>
			) : isLoading ? (
				<div className="text-muted-foreground flex items-center gap-2 p-6 text-sm">
					<Loader2 className="h-4 w-4 animate-spin" />
					{t("users.loading")}
				</div>
			) : users.length === 0 ? (
				<div className="flex flex-col items-center justify-center gap-2 rounded-sm border p-12 text-center">
					<UserRound className="text-muted-foreground h-10 w-10" strokeWidth={1} />
					<p className="font-medium">{t("users.emptyTitle")}</p>
					<p className="text-muted-foreground max-w-md text-sm">{t("users.emptyDescription")}</p>
				</div>
			) : (
				<div className="overflow-hidden rounded-sm border">
					<Table>
						<TableHeader>
							<TableRow>
								<TableHead>{t("users.columns.user")}</TableHead>
								<TableHead>{t("users.columns.source")}</TableHead>
								<TableHead>{t("users.columns.role")}</TableHead>
								<TableHead>{t("users.columns.status")}</TableHead>
								<TableHead>{t("users.columns.lastLogin")}</TableHead>
								<TableHead className="w-20 text-right">{t("users.columns.actions")}</TableHead>
							</TableRow>
						</TableHeader>
						<TableBody>
							{users.map((user) => (
								<TableRow key={user.id} data-testid={`user-row-${user.id}`}>
									<TableCell>
										<div className="font-medium">{user.name || user.username || user.email || user.subject}</div>
										<div className="text-muted-foreground text-xs">{user.email || user.subject}</div>
									</TableCell>
									<TableCell>
										<Badge variant="outline">{user.source === "idp" ? t("users.source.idp") : t("users.source.admin")}</Badge>
									</TableCell>
									<TableCell>
										<Select value={user.role} onValueChange={(role) => changeRole(user, role)} disabled={isUpdating}>
											<SelectTrigger size="sm" className="w-[130px]" data-testid={`user-role-${user.id}`}>
												<SelectValue />
											</SelectTrigger>
											<SelectContent>
												<SelectItem value="admin">{t("users.roles.admin")}</SelectItem>
												<SelectItem value="member">{t("users.roles.member")}</SelectItem>
												<SelectItem value="viewer">{t("users.roles.viewer")}</SelectItem>
											</SelectContent>
										</Select>
									</TableCell>
									<TableCell>
										<button
											type="button"
											onClick={() => toggleActive(user)}
											disabled={isUpdating}
											className="cursor-pointer disabled:cursor-not-allowed"
											data-testid={`user-status-${user.id}`}
										>
											<Badge variant={user.active ? "success" : "secondary"}>{user.active ? t("users.active") : t("users.inactive")}</Badge>
										</button>
									</TableCell>
									<TableCell className="text-muted-foreground text-sm">{formatDate(user.last_login_at)}</TableCell>
									<TableCell className="text-right">
										<AlertDialog>
											<AlertDialogTrigger asChild>
												<Button variant="ghost" size="icon" disabled={isDeleting} data-testid={`user-delete-${user.id}`}>
													<Trash2 className="h-4 w-4" />
												</Button>
											</AlertDialogTrigger>
											<AlertDialogContent>
												<AlertDialogHeader>
													<AlertDialogTitle>{t("users.deleteTitle")}</AlertDialogTitle>
													<AlertDialogDescription>
														{t("users.deleteDescription", { name: user.email || user.username || user.subject })}
													</AlertDialogDescription>
												</AlertDialogHeader>
												<AlertDialogFooter>
													<AlertDialogCancel>{t("users.cancel")}</AlertDialogCancel>
													<AlertDialogAction onClick={() => remove(user)}>{t("users.delete")}</AlertDialogAction>
												</AlertDialogFooter>
											</AlertDialogContent>
										</AlertDialog>
									</TableCell>
								</TableRow>
							))}
						</TableBody>
					</Table>
				</div>
			)}
		</div>
	);
}

export default UsersView;