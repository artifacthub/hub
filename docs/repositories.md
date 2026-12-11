# Repositories guide

Artifact Hub allows publishers to list their content in an automated way. Publishers can add their repositories from the control panel, accessible from the top right menu after signing in. It's possible to create an organization and add repositories to it instead of adding them to the user's account. Repositories will be indexed periodically to always display the most up-to-date content.

The following repositories kinds are supported at the moment:

- [Argo templates repositories](https://github.com/artifacthub/hub/blob/master/docs/argo_templates_repositories.md)
- [Backstage plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/backstage_plugins_repositories.md)
- [Bootable containers repositories](https://github.com/artifacthub/hub/blob/master/docs/bootable_containers_repositories.md)
- [Containers images repositories](https://github.com/artifacthub/hub/blob/master/docs/container_images_repositories.md)
- [CoreDNS plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/coredns_plugins_repositories.md)
- [Falco rules repositories](https://github.com/artifacthub/hub/blob/master/docs/falco_rules_repositories.md)
- [Headlamp plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/headlamp_plugins_repositories.md)
- [Helm charts repositories](https://github.com/artifacthub/hub/blob/master/docs/helm_charts_repositories.md)
- [Helm plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/helm_plugins_repositories.md)
- [Inspektor gadgets repositories](https://github.com/artifacthub/hub/blob/master/docs/inspektor_gadgets_repositories.md)
- [Kagent agents repositories](https://github.com/artifacthub/hub/blob/master/docs/kagent_agents_repositories.md)
- [KCL modules repositories](https://github.com/artifacthub/hub/blob/master/docs/kcl_modules_repositories.md)
- [KEDA scalers repositories](https://github.com/artifacthub/hub/blob/master/docs/keda_scalers_repositories.md)
- [Keptn integrations repositories](https://github.com/artifacthub/hub/blob/master/docs/keptn_integrations_repositories.md)
- [Knative client plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/knative_client_plugins_repositories.md)
- [Krew kubectl plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/krew_kubectl_plugins_repositories.md)
- [KubeArmor policies repositories](https://github.com/artifacthub/hub/blob/master/docs/kubearmor_policies_repositories.md)
- [Kubewarden policies repositories](https://github.com/artifacthub/hub/blob/master/docs/kubewarden_policies_repositories.md)
- [Kyverno policies repositories](https://github.com/artifacthub/hub/blob/master/docs/kyverno_policies_repositories.md)
- [Meshery designs repositories](https://github.com/artifacthub/hub/blob/master/docs/meshery_designs_repositories.md)
- [OLM operators repositories](https://github.com/artifacthub/hub/blob/master/docs/olm_operators_repositories.md)
- [OPA policies repositories](https://github.com/artifacthub/hub/blob/master/docs/opa_policies_repositories.md)
- [OpenCost plugins repositories](https://github.com/artifacthub/hub/blob/master/docs/opencost_plugins_repositories.md)
- [Radius recipes repositories](https://github.com/artifacthub/hub/blob/master/docs/radius_recipes_repositories.md)
- [Tekton pipelines repositories](https://github.com/artifacthub/hub/blob/master/docs/tekton_pipelines_repositories.md)
- [Tekton tasks repositories](https://github.com/artifacthub/hub/blob/master/docs/tekton_tasks_repositories.md)
- [Tekton stepactions repositories](https://github.com/artifacthub/hub/blob/master/docs/tekton_stepactions_repositories.md)
- [Tinkerbell actions repositories](https://github.com/artifacthub/hub/blob/master/docs/tinkerbell_actions_repositories.md)

This guide also contains additional information about the following repositories topics:

- [Repositories guide](#repositories-guide)
  - [Verified publisher](#verified-publisher)
  - [Official status](#official-status)
  - [Ownership claim](#ownership-claim)
  - [Private repositories](#private-repositories)
  - [Repository files](#repository-files)
  - [Size limits](#size-limits)

## Verified publisher

Repositories and the packages they provide can display a special label named `Verified publisher`. This label indicates that the repository publisher *owns or has control* over the repository. Users may rely on it to decide if they want to use a given package or not.

Publishers can be verified through the [artifacthub-repo.yml](https://github.com/artifacthub/hub/blob/master/docs/metadata/artifacthub-repo.yml) repository metadata file. In the repositories tab in the Artifact Hub control panel, the repository identifier is exposed on each repository's card (ID). To proceed with the verification, an `artifacthub-repo.yml` metadata file must be added to the repository including that **ID** in the `repositoryID` field. The next time the repository is processed, the verification will be checked and the flag will be enabled if it succeeds.

*Please note that the **artifacthub-repo.yml** metadata file must be located at the repository URL's path. In Helm repositories, for example, this means it must be located at the same level of the chart repository **index.yaml** file, and it must be served from the chart repository HTTP server as well.*

*The verified publisher flag won't be set until the next time the repository is processed. Please keep in mind that the repository won't be processed if it hasn't changed since the last time it was processed. Depending on the repository kind, this is checked in a different way. For Helm http based repositories, we consider it has changed if the `index.yaml` file changes (the `generated` field is ignored when performing this check). For git based repositories, it does when the hash of the last commit in the branch you set up changes.*

## Official status

In Artifact Hub, the `official` status means that the publisher **owns the software** a package primarily focuses on. It lets users know that a package is provided by the creators or maintainers of that software, which is often a good indication of what to expect from it and helps them make decisions when choosing among multiple options. For this reason, it is only granted when users would clearly recognize the package as the official one. Please note that Artifact Hub does not review the quality of official packages.

Owning the package is not enough to obtain it. The `official` status **cannot be granted** when:

- **The package focuses on software owned by someone else.** A [chart used to install Consul](https://artifacthub.io/packages/helm/hashicorp/consul) would need to be published by the owner of the Consul software (*HashiCorp* in this case), not just the owner of the chart. The same applies to operators, exporters, plugins or integrations built for someone else's software, even if you wrote them from scratch or yours is the only option available: a MySQL operator would need to be published by *MySQL/Oracle*, and a [Tekton task used to perform operations on Google Cloud](https://artifacthub.io/packages/tekton-task/tekton-catalog-tasks/gcloud) by *Google* (not by *Tekton*).
- **The package name includes the name of a product or organization the publisher doesn't own.** Users could think the package is provided or endorsed by them. For example, a package named `kubernetes-dashboard` would need to be published by the *Kubernetes* project.
- **The package name is generic.** A name that describes a category or a task (like `backup-operator` or `pdf-converter`) could be used by multiple packages with a similar purpose, and none of them should have this status over the others. A name that uniquely identifies your software works fine.

The `official` status can be granted at the repository or package level. When it is granted for a repository, all packages available on it will display the `official` badge, so all packages in the repository **must** be official. If only some of the packages in your repository are official, please list them in the `Official packages` field when submitting the official status request.

**Before applying for this status, please make sure your repository complies with the following requirements:**

- The repository has already obtained the [Verified publisher](https://artifacthub.io/docs/topics/repositories/#verified-publisher) status.
- The user requesting the status is the publisher of the repository in Artifact Hub, or belongs to the organization publishing it.
- If the package belongs to an organization or company, the repository is published under that organization in Artifact Hub, not under a user account. You can create an organization and transfer the repository to it from the control panel.
- All official packages available in the repository provide a `README.md` file with some documentation that can be displayed on Artifact Hub.

Once you have verified that the requirements are met, please file an issue [using this template](https://github.com/artifacthub/hub/issues/new?assignees=&labels=official+status+request&template=official-status-request.md&title=%5BOFFICIAL%5D+Your+repository+or+project+name) to apply.

## Ownership claim

Any user is free to add any repository they wish to Artifact Hub. In some situations, legit owners may want to claim the ownership on an already published repository in order to publish it themselves. This process can be easily done in an automated way from the Artifact Hub control panel.

First, an [artifacthub-repo.yml](https://github.com/artifacthub/hub/blob/master/docs/metadata/artifacthub-repo.yml) metadata file must be added to the repository you want to claim the ownership for. Only the `owners` section of the metadata file is required to be set up for this process. The `repositoryID` field can be omitted as the user claiming the ownership doesn't know it yet. The user requesting the ownership claim **must** appear in the list of owners in the metadata file, and the email listed **must** match with the one used to sign in in Artifact Hub. This information will be used during the process to verify that the requesting user actually owns the repository.

Once the repository metadata file has been set up, you can proceed from the Artifact Hub control panel. In the repositories tab, click on `Claim Ownership`. You'll need to enter the repository you'd like to claim the ownership for, as well as the destination entity, which can be the user performing the request or an organization. If the metadata file was set up correctly, the process should complete successfully.

*Please note that the **artifacthub-repo.yml** metadata file must be located at the repository URL's path. In Helm repositories, for example, this means it must be located at the same level of the chart repository **index.yaml** file, and it must be served from the chart repository HTTP server as well.*

## Private repositories

Artifact Hub supports adding private repositories. By default this feature is disabled, but you can enable it in your own Artifact Hub deployment setting the `hub.server.allowPrivateRepositories` configuration setting to `true`. When enabled, you'll be allowed to add the authentication credentials for the repository in the add/update repository modal in the control panel. Credentials are not exposed in the Artifact Hub UI, so users will need to get them separately. The installation instructions modal will display a warning to users when the package displayed belongs to a private repository.

The credentials stored for a repository cannot be viewed, but they can be replaced or removed from the update repository modal. They are bound to the repository url they were provided for: when the url of a private repository is changed, its credentials must be provided again. In addition to this, when the [ownership of a private repository is claimed](#ownership-claim), the credentials stored for it are removed, so the new owner will need to provide their own before the repository can be processed again.

In Helm charts repositories served over http, credentials are only sent to urls that use the same scheme, host and port as the repository url. This means that charts listed in the index file using an absolute url that points to a different location will be fetched without the credentials of the repository. Similarly, when files are downloaded over http, credentials are not forwarded once a redirect leaves the location of the repository. Requests to git repositories and OCI registries are made by their own clients, which apply their own rules.

*Please note that this feature is not enabled in `artifacthub.io`.*

## Repository files

Artifact Hub applies the following rules when processing repositories:

- In repositories kinds whose packages are read from a git repository, only files located in the repository are read. Paths provided in metadata files (like the `logoPath` field in the package metadata file, or the objects referenced from a Gatekeeper suite file) and symbolic links must not point to a location outside of the repository.
- Files larger than 10 MiB read from a git repository are not processed. This limit also applies to the total size of the files collected for a package when their number is not fixed (like policies files or the files referenced from a Gatekeeper suite file).
- Packages names cannot be `.` or contain `/`, `\` or `..`.

Files that do not comply with these rules are not read, and packages using an invalid name are not registered. This may prevent the affected packages from being listed.

## Size limits

Artifact Hub limits the size of the content it obtains from remote locations when processing repositories:

- The index file of a Helm repository cannot be larger than 50 MiB. Repositories with a larger index file are not processed.
- Helm chart archives cannot be larger than 20 MiB, and their content cannot be larger than 100 MiB once decompressed, including the content of the charts packaged in them. Chart versions that exceed these limits are not processed.
- Git repositories cannot be larger than 8 GiB. This applies, separately, to the data received when cloning them, to the sum of the sizes of the objects they contain (files, directories and commits, each of them counted once no matter how many times it is used) and to the sum of the sizes of their files. They cannot contain an object larger than 100 MiB (a file, usually), objects requiring more than 256 MiB to rebuild from a delta chain (or 156 MiB across all delta targets in a pack when any hash-based delta is present), more than 1,048,576 objects, more than 1,048,576 files and directories, or directories nested more than 256 levels deep. Names cannot be longer than 255 bytes and paths cannot be longer than 4,096 bytes, and the paths of all files and directories cannot take more than 64 MiB in total. Repositories that exceed these limits are not processed. In Tekton repositories that use git based versioning, these limits apply to the tags as well.
- Except for Tekton repositories that use git based versioning, a git repository rejected for exceeding these limits is not processed again until a new commit is pushed to the tracked branch.
- The repository metadata file cannot be larger than 1 MiB when it is fetched from a remote location (a Helm repository or an OCI registry).
- Helm provenance files and the readme files of container images cannot be larger than 1 MiB.
- The config of a container image cannot be larger than 4 MiB when it is read to get the labels of the image.
- When content is obtained from an OCI artifact (repository metadata, Helm charts and provenance files), each of its manifests and indexes cannot be larger than 4 MiB or have more than 512 entries (manifests or layers). Up to 3 levels of indexes are followed, and no more than 64 manifests are fetched to locate the content.
- The manifests and indexes of container images cannot be larger than 4 MiB.
- When the tags of a repository stored in an OCI registry are listed (as it is done to find the versions of the Helm charts stored in them), it cannot have more than 10,000 tags, and tags cannot be longer than 128 characters. Repositories that exceed these limits are not processed.
- Logo images cannot be larger than 2 MiB. Unless they are in SVG format, they cannot have more than 16 megapixels (e.g. 4096x4096) or a side longer than 16384 pixels either. This also applies to the images read from a git repository and to the ones uploaded from the control panel.

The limits for the Helm index file, chart archives and the size of git repositories are defaults: you can change them in your own Artifact Hub deployment with the `limits.helmIndexSize`, `limits.helmChartArchiveSize` and `limits.gitRepositorySize` configuration settings. If you raise `limits.gitRepositorySize` or upgrade to a release with higher limits after a git repository has already been rejected, run the tracker once with `tracker.bypassDigestCheck` enabled to reprocess it without waiting for a new commit.

Content that exceeds these limits is not processed, and the corresponding error is added to the repository's tracking errors log when applicable.
