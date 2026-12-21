# Changelog

## 0.1.1

- `iic_server`: `private_ip` is now known at plan time when `fixed_ip` is set,
  including when the server is replaced. Resources built from it (such as
  `iic_security_group_rule.remote_cidr`) are no longer replaced along with
  the server. If the API assigns a different address than `fixed_ip`, the
  apply fails with "Provider produced inconsistent result after apply".

## 0.1.0

- Initial release.
