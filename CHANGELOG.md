# Changelog

## Unreleased

### Fixed

- `get-live-variant` (and `Deploy`'s internal variant detection) no longer
  reports `Service is during deployment` based on ECS TaskSet count. A stale
  `DRAINING` TaskSet can linger in ECS well after a CodeDeploy deployment has
  already reached a terminal state (`Succeeded`/`Failed`/`Stopped`), which
  previously caused false failures right after a deployment was stopped.
- `ListDeployments` (CodeDeploy) was missing the `Baking` status from its
  active-deployment filter, which could cause `RollbackLatestDeployment`,
  `ContinueLatestDeployment` and `WaitForLatest` to miss a deployment that was
  currently in its bake-time window.
- `Deploy` no longer silently swallows errors from the live-variant check. It
  now only ignores the expected "no live variant yet" case (first deployment)
  and propagates any other error (e.g. CodeDeploy API errors, a genuinely
  active deployment, malformed target group data).

### Changed

- `GetLiveVariant` now determines "is a deployment in progress" by querying
  CodeDeploy directly (`ListDeployments` against the deployment's
  app/group, authoritative source), instead of inferring it from ECS
  TaskSets.
- `GetLiveVariant` now resolves the live variant from the ECS TaskSet whose
  `Status` is `PRIMARY`, reading the target group ARN from that TaskSet's own
  `LoadBalancers` entry instead of the service-level `LoadBalancers` field.
- `Deployment.GetLiveVariant` interface signature changed: it now accepts
  `codedeployApp` and `codedeployGroup` in addition to `clusterName` and
  `serviceName`.
- The `get-live-variant` CLI command accepts new optional
  `--codedeployApp` / `--codedeployGroup` flags, defaulting to
  `--serviceName` when not provided (same convention as the `deploy`
  command).
