package catalog

import (
	"context"
	"errors"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"
)

const backupTrust = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"backup.amazonaws.com"},"Action":"sts:AssumeRole"}]}`

func (a *App) createBackupRole(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account   string `json:"account"`
		Confirmed bool   `json:"confirmed"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !req.Confirmed || req.Account == "" {
		http.Error(w, "Review the account and confirm role creation.", http.StatusBadRequest)
		return
	}
	if !a.gate.TryLock() {
		http.Error(w, "Another operation is running.", http.StatusConflict)
		return
	}
	defer a.gate.Unlock()
	opts, cloud := a.storageSnapshot()
	c, ok := cloud.(*AWSCloud)
	if !ok || a.storage == nil || opts.Table == "" || c.roles == nil || c.identityClient == nil {
		http.Error(w, "Connect a DynamoDB table first.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metadataTimeout)
	defer cancel()
	identity, err := callerAccount(ctx, c.identityClient)
	if err != nil || identity.AccountID != req.Account {
		http.Error(w, "Could not verify the reviewed AWS account. Check your credentials and try again.", http.StatusConflict)
		return
	}
	lookup := &iam.GetRoleInput{RoleName: aws.String(defaultBackupRole)}
	_, err = c.roles.GetRole(ctx, lookup)
	if err == nil {
		http.Error(w, "The role already exists. Use Check role to load it.", http.StatusConflict)
		return
	}
	var api smithy.APIError
	if !errors.As(err, &api) || api.ErrorCode() != "NoSuchEntity" {
		http.Error(w, "Could not verify that the role is missing. Check iam:GetRole access.", http.StatusBadGateway)
		return
	}
	// Never attach policies after an ambiguous create or to a pre-existing role.
	created, err := c.roles.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName: lookup.RoleName, Path: aws.String("/service-role/"), AssumeRolePolicyDocument: aws.String(backupTrust),
	}, func(o *iam.Options) { o.Retryer = aws.NopRetryer{} })
	if err != nil {
		if isDenied(err) {
			http.Error(w, "AWS denied iam:CreateRole for the default backup role.", http.StatusForbidden)
			return
		}
		http.Error(w, "Creation was not confirmed. Check the role and its permissions in IAM before retrying.", http.StatusBadGateway)
		return
	}
	expected := "arn:" + identity.Partition + ":iam::" + identity.AccountID + ":role/service-role/" + defaultBackupRole
	if created.Role == nil || aws.ToString(created.Role.Arn) != expected || aws.ToString(created.Role.RoleId) == "" {
		http.Error(w, "Could not verify the created role. Check IAM before continuing.", http.StatusBadGateway)
		return
	}
	visible, err := iam.NewRoleExistsWaiter(c.roles).WaitForOutput(ctx, lookup, metadataTimeout)
	if err != nil || visible.Role == nil || aws.ToString(visible.Role.RoleId) != *created.Role.RoleId {
		http.Error(w, "Role created but could not be verified. No policies were attached. Finish setup in IAM.", http.StatusBadGateway)
		return
	}
	for _, policy := range []string{"AWSBackupServiceRolePolicyForBackup", "AWSBackupServiceRolePolicyForRestores"} {
		_, err = c.roles.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{
			RoleName: lookup.RoleName, PolicyArn: aws.String("arn:" + identity.Partition + ":iam::aws:policy/service-role/" + policy),
		})
		if err != nil {
			http.Error(w, "Role created, but attachment of "+policy+" was not confirmed. Check iam:AttachRolePolicy and finish both policy attachments in IAM before scheduling.", http.StatusBadGateway)
			return
		}
	}
	writeJSON(w, map[string]string{"name": defaultBackupRole, "arn": expected})
}
