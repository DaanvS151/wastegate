# Sign-in and permissions

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md) · [Privacy](privacy.md)

| Method | Reaches | Notes |
|---|---|---|
| Azure CLI | every account and workspace you can see, in every directory | uses `az login` |
| Browser sign-in | every account, in every directory | opens your browser; work or school accounts |
| Device code | every account, in every directory | for another device or a remote session |
| Azure PowerShell / Developer CLI | every account, in every directory | `Connect-AzAccount` / `azd auth login` |
| Service principal (secret or certificate) | every account it can see | tenant, client ID and secret or certificate |
| Managed identity | every account it can see | on Azure VMs and services |
| Environment variables | every account it can see | `--method env`, command line only |
| Automatic | every account, in every directory | DefaultAzureCredential: environment, then the above |
| Account key | one account | full access |
| SAS token or SAS URL | one account, container or folder | scoped and time-limited; a folder's SAS URL opens at its folder |
| Connection string | one account | key or SAS; `UseDevelopmentStorage=true` for Azurite; `EndpointSuffix` for other Azure clouds |
| Public container | one container | anonymous and read-only, for containers that allow anonymous listing |

Microsoft Fabric, the account list, Azure Monitor, costs, lifecycle rules and Traffic need a Microsoft Entra ID sign-in (the first eight methods).

A tenant ID makes any sign-in reach that directory alone. A personal Microsoft account needs one: the ID of the directory it was added to. Service principals and managed identities live in one directory.

**Roles:**
- Scanning, preview and download need **Storage Blob Data Reader** on the account or container.
- Changing tiers, deleting, editing and uploading need **Storage Blob Data Contributor**.
- The account list, account settings, Azure Monitor sizes and traffic need **Reader** on the subscription or resource group.
- Billed costs need **Cost Management Reader** (or Reader).
- Applying lifecycle rules needs a role that can write the account's management policy, such as **Storage Account Contributor**.
- Fabric needs a workspace role that lets you read the items' data.
- **Without a data role**, a sign-in whose role can read the account keys (Owner, Contributor, Storage Account Contributor, Reader and Data Access) reads and changes data with the account key instead: a role that can read the keys can read the data anyway. Wastegate says so on screen, records changes under your name "with the account key", and keeps the key in memory only. Accounts that turn key access off need a data role. Plain Reader can list containers but read no blobs.
- **Access given per container** (or per folder, in Data Lake): a scan reads what it can and names the containers and folders that refused access, rather than stopping. When nothing can be read, the containers are still listed, marked, with why in a note. When the account won't list its containers at all, Wastegate offers to open one by name (**Enter a name** takes an account, a container and a folder).
- **Other Azure clouds** (Azure China, US Government) work through SAS URLs, connection strings with their `EndpointSuffix`, and public containers; Microsoft Entra sign-in reaches the global Azure cloud only.

On the command line, choose a method with `--method cli|browser|device|sp|cert|mi|powershell|azd|env|default`, plus `--tenant`, `--client-id`, `--cert`, `--key`, `--sas` and `--conn`. For keys, prefer the environment variables `AZURE_STORAGE_KEY`, `AZURE_STORAGE_SAS_TOKEN`, `AZURE_STORAGE_CONNECTION_STRING` and `AZURE_CLIENT_SECRET`, so secrets stay out of your shell history.
