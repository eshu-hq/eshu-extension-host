# internal/registry

Reads the component home (`ESHU_COMPONENT_HOME`): on-disk producer
grants (re-read on every emission so revocations fail closed without
a restart), the component manifest (collector binary resolution,
SDK protocol selection `v1alpha1`–`v1alpha4`, paged-protocol
classification), and emission authorization over decoded facts.
Every read failure denies, never allows.
