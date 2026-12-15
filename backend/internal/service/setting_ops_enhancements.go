package service

const SettingKeyRegistrationEmailAliasBlockEnabled = "registration_email_alias_block_enabled"

func parseRegistrationEmailAliasBlockEnabled(raw string) bool {
	return raw != "false"
}

const (
	SettingKeyErrorRequestsBalanceMode = "error_requests_balance_mode"
	ErrorRequestsBalanceHide           = "hide"
	ErrorRequestsBalanceCollapse       = "collapse"
)

func parseErrorRequestsBalanceMode(raw string) string {
	if raw == ErrorRequestsBalanceCollapse {
		return ErrorRequestsBalanceCollapse
	}
	return ErrorRequestsBalanceHide
}
