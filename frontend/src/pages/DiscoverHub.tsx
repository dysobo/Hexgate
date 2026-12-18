import { Navigate, useNavigate, useSearchParams } from "react-router-dom"
import { SlidersHorizontal } from "lucide-react"
import { Button } from "@/components/ui/button"
import SubscriptionsPage from "@/pages/Subscriptions"

export default function DiscoverHub() {
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()

  if (searchParams.get("tab") === "hexpool") {
    return <Navigate to="/settings/hexpool" replace />
  }

  const settingsAction = (
    <Button
      variant="outline"
      size="sm"
      className="h-8 rounded-full px-3 text-xs"
      onClick={() => navigate("/settings/extensions")}
    >
      <SlidersHorizontal className="h-3.5 w-3.5" />
      源与下载器
    </Button>
  )

  return <SubscriptionsPage settingsAction={settingsAction} />
}
