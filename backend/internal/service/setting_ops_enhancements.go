package service

const SettingKeyRegistrationEmailAliasBlockEnabled = "registration_email_alias_block_enabled"

func parseRegistrationEmailAliasBlockEnabled(raw string) bool {
	return raw != "false"
}
