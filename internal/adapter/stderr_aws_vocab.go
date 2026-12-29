// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import "github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"

// AWS timing figure types ride the cutovercontract seam; these
// aliases keep the adapter's parser and scanner spelling short while
// the worker reads the same definitions.
type (
	// AWSServiceReadTiming aliases the seam timing type.
	AWSServiceReadTiming = cutovercontract.AWSServiceReadTiming
	// AWSPostureReadFigures aliases the seam posture type.
	AWSPostureReadFigures = cutovercontract.AWSPostureReadFigures
	// AWSReadTimings aliases the seam aggregate type.
	AWSReadTimings = cutovercontract.AWSReadTimings
	// StderrDiagnostics aliases the seam diagnostics type.
	StderrDiagnostics = cutovercontract.StderrDiagnostics
	// RunOutcome aliases the seam detailed-run outcome type.
	RunOutcome = cutovercontract.RunOutcome
)

// canonicalAWSServices is the static host-canonical AWS service
// vocabulary superset: Eshu core's schedulable service kinds
// (internal/contract/freshness/aws supportedServiceKinds, sorted)
// plus the collector-only ssm_host_inventory and trustedadvisor.
// Every satellite "service" value validates against this list and is
// replaced with the host constant, so no unvalidated satellite string
// ever reaches a log line. Keep sorted; TestCanonicalAWSServiceVocabulary
// pins membership spot checks.
var canonicalAWSServices = []string{
	"accessanalyzer", "acm", "acm-pca", "amp", "amplify", "apigateway", "apigatewayv2",
	"appconfig", "appflow", "applicationautoscaling", "appmesh", "apprunner", "appstream",
	"appsync", "athena", "auditmanager", "autoscaling", "backup", "batch", "bedrock",
	"cleanrooms", "cloudformation", "cloudfront", "cloudhsmv2", "cloudtrail", "cloudwatch",
	"cloudwatchlogs", "codeartifact", "codebuild", "codecommit", "codedeploy", "codeguru",
	"codepipeline", "cognito", "computeoptimizer", "config", "controltower", "databrew",
	"datasync", "datazone", "dax", "detective", "directconnect", "dms", "docdb",
	"docdbelastic", "drs", "ds", "dynamodb", "ec2", "ecr", "ecs", "efs", "eks",
	"elasticache", "elasticbeanstalk", "elb", "elbv2", "emr", "eventbridge", "firehose",
	"fis", "fms", "fsx", "globalaccelerator", "glue", "grafana", "guardduty", "iam",
	"imagebuilder", "inspector2", "keyspaces", "kinesis", "kinesisanalyticsv2", "kms",
	"lakeformation", "lambda", "licensemanager", "lightsail", "location", "macie2",
	"memorydb", "mgn", "mq", "msk", "mwaa", "neptune", "networkfirewall", "networkmanager",
	"opensearch", "opensearchserverless", "organizations", "outposts", "pinpoint", "proton",
	"quicksight", "ram", "rds", "redshift", "resiliencehub", "resourcegroups", "rolesanywhere",
	"route53", "route53recoverycontrolconfig", "route53resolver", "s3", "sagemaker",
	"secretsmanager", "securityhub", "securitylake", "servicecatalog", "servicecatalogappregistry",
	"servicediscovery", "servicequotas", "ses", "shield", "signer", "sns", "sqs", "ssm",
	"ssoadmin", "stepfunctions", "storagegateway", "synthetics", "timestream", "transfer",
	"transitgateway", "verifiedaccess", "verifiedpermissions", "vpc", "vpclattice", "wafv2",
	"workspaces", "xray",
	// Collector-only services declared by eshu-collector-aws-cloud
	// that core does not schedule through freshness.
	"ssm_host_inventory", "trustedadvisor",
}

// knownAWSServices maps every host-recognized AWS service name to its
// host-owned constant string. Callers retain only the map value,
// never the satellite's decoded string.
var knownAWSServices = func() map[string]string {
	vocab := make(map[string]string, len(canonicalAWSServices))
	for _, svc := range canonicalAWSServices {
		vocab[svc] = svc
	}
	return vocab
}()

// canonicalAWSService maps a satellite-supplied AWS service name to
// the host-owned constant string, returning ("", false) when the name
// is not in the static vocabulary.
func canonicalAWSService(name string) (string, bool) {
	canon, ok := knownAWSServices[name]
	return canon, ok
}
