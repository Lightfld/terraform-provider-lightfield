# <object_type>/<pipeline ID or slug>; quote it so the shell leaves the $ alone
terraform import lightfield_pipeline.renewals '$opportunity/renewals'

# The built-in opportunity pipeline can't be created, only imported. Add a resource for it, then:
terraform import lightfield_pipeline.default '$opportunity/$default-pipeline'
