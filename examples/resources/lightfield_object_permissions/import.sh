# Creating the resource replaces every rule on the type. To adopt the
# existing rules instead, import the type before the first apply (quote the $)
terraform import lightfield_object_permissions.accounts '$account'
